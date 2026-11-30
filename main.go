// Command ge-sda-application-status checks the status of an application registered with the
// Public Service Development Agency of Georgia (sda.gov.ge).
//
// The agency's search form is protected by Google reCAPTCHA v2. The tool opens
// a Chrome window with the application number and code already filled in,
// ticks the "I'm not a robot" checkbox and presses Search (if Google answers
// with a picture challenge, the user solves it in the window), then intercepts
// the API response, prints the status and compares it with the result of the
// previous run.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const (
	finderURL = "https://services.sda.gov.ge/index#/extApp/externalApplicationFinder"
	apiHost   = "servicesapi.sda.gov.ge"
	apiPath   = "/api/externalApplication"
)

// isAPIURL reports whether u is the application lookup endpoint itself, and not
// e.g. /api/externalApplication-post.
func isAPIURL(u string) bool {
	p, err := url.Parse(u)

	return err == nil && p.Host == apiHost && p.Path == apiPath
}

type config struct {
	number      string
	code        string
	lang        string
	timeout     time.Duration
	dataDir     string
	notify      bool
	auto        bool
	showVersion bool
}

func main() {
	cfg, err := parseFlags()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		flag.Usage()
		os.Exit(2)
	}

	if cfg.showVersion {
		if err := printVersion(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}

		return
	}

	if err := run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func parseFlags() (config, error) {
	defDir := defaultDataDir()

	var cfg config

	flag.StringVar(&cfg.number, "number", os.Getenv("SDA_NUMBER"), "application registration number (env SDA_NUMBER)")
	flag.StringVar(&cfg.code, "code", os.Getenv("SDA_CODE"), "application code word (env SDA_CODE)")
	flag.StringVar(&cfg.lang, "lang", os.Getenv("SDA_LANG"), "language of the page and of the API response: ka-ge, en-us or ru-ru; empty keeps the site's ka-ge (env SDA_LANG)")
	flag.DurationVar(&cfg.timeout, "timeout", 5*time.Minute, "how long to wait for the captcha to be solved")
	flag.StringVar(&cfg.dataDir, "data-dir", defDir, "where to keep the Chrome profile and the last result (env SDA_DATA_DIR)")
	flag.BoolVar(&cfg.notify, "notify", true, "show a macOS notification when the status changes")
	flag.BoolVar(&cfg.auto, "auto", true, "tick the captcha checkbox and press Search automatically")
	flag.BoolVar(&cfg.showVersion, "version", false, "print the version and exit")
	flag.Parse()

	if cfg.showVersion {
		return cfg, nil
	}

	if cfg.number == "" || cfg.code == "" {
		return cfg, errors.New("both -number and -code are required")
	}

	switch cfg.lang {
	case "", "ka-ge", "en-us", "ru-ru":
	default:
		return cfg, fmt.Errorf("unsupported -lang %q: use ka-ge, en-us or ru-ru", cfg.lang)
	}

	return cfg, nil
}

// defaultDataDir is $SDA_DATA_DIR, or else a folder in the user config dir
// (~/Library/Application Support/sda-status on macOS). It does not depend on
// the current directory, so the previous result is found wherever the tool
// runs from.
func defaultDataDir() string {
	if dir := os.Getenv("SDA_DATA_DIR"); dir != "" {
		return dir
	}

	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}

	return filepath.Join(dir, "sda-status")
}

func run(cfg config) error {
	if err := os.MkdirAll(cfg.dataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}

	raw, err := fetchViaBrowser(cfg)
	if err != nil {
		return err
	}

	app, err := parseApplication(raw)
	if err != nil {
		return err
	}

	// The frontend itself guards with `e = e || {}`, so an empty/null 200 is
	// possible. Do not overwrite the saved state with it or fire a false alert.
	if app.Status == "" {
		return fmt.Errorf("API response has no status, result not saved: %.300s", raw)
	}

	app.print(os.Stdout)

	statePath := filepath.Join(cfg.dataDir, sanitize(cfg.number)+".json")

	prev, err := loadPrevious(statePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning: cannot read previous result:", err)
	}

	switch {
	case prev == nil:
		fmt.Println("\nFirst check: the result is saved for comparison.")
	case prev.fingerprint() != app.fingerprint():
		msg := fmt.Sprintf("Status changed: %q → %q", prev.Status, app.Status)
		if prev.statusKey() == app.statusKey() {
			msg = "The application changed (documents or dates)."
		}

		fmt.Println("\n⚠️ ", msg)

		if cfg.notify {
			notify("SDA: application "+cfg.number, msg)
		}
	default:
		fmt.Println("\nNo changes since the last check.")
	}

	if err := os.WriteFile(statePath, prettyJSON(raw), 0o600); err != nil {
		return fmt.Errorf("save result: %w", err)
	}

	if abs, err := filepath.Abs(statePath); err == nil {
		statePath = abs
	}

	fmt.Println("Full response:", statePath)

	return nil
}

// fetchViaBrowser opens a visible Chrome window on the search form and waits
// until the page receives a successful response from the application API.
func fetchViaBrowser(cfg config) ([]byte, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		// Removes headless, hide-scrollbars, mute-audio and enable-automation.
		chromedp.VisibleWindow,
		chromedp.Flag("start-maximized", false),
		// A persistent profile makes reCAPTCHA trust the browser more over time,
		// so the image challenge shows up less often.
		chromedp.UserDataDir(filepath.Join(cfg.dataDir, "chrome-profile")),
		chromedp.WindowSize(1100, 900),
	)

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelAlloc()

	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()

	ctx, cancelTimeout := context.WithTimeout(ctx, cfg.timeout)
	defer cancelTimeout()

	type result struct {
		body []byte
		err  error
	}

	results := make(chan result, 1)
	pending := map[network.RequestID]int64{}

	// Listen keeps the order of the events across types (responseReceived comes
	// before loadingFinished). The callback runs on the reader goroutine, so it
	// must not issue commands itself.
	err := chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventResponseReceived:
			// The request carries a custom "captcha" header, so Chrome sends a
			// CORS preflight (OPTIONS → 204) to the same URL first.
			if e.Type == network.ResourceTypePreflight || !isAPIURL(e.Response.URL) {
				return
			}

			pending[e.RequestID] = e.Response.Status
		case *network.EventLoadingFinished:
			status, ok := pending[e.RequestID]
			if !ok {
				return
			}

			delete(pending, e.RequestID)

			id := e.RequestID

			if status != 200 {
				// The body is the server's own message, e.g. "application with
				// this number and code was not found".
				go func() {
					res, _ := chromedp.Call(ctx, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})
					fmt.Printf("Server responded %d: %.300s\nCheck the number and code, or try again in the browser window.\n",
						status, strings.Trim(string(res.Body), "\" \r\n"))
				}()

				return
			}

			go func() {
				res, err := chromedp.Call(ctx, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})

				select {
				case results <- result{body: res.Body, err: err}:
				default:
				}
			}()
		}
	})
	if err != nil {
		return nil, fmt.Errorf("start browser: %w", err)
	}

	q := url.Values{}
	q.Set("number", cfg.number)
	q.Set("code", cfg.code)

	target := finderURL + "?" + q.Encode()

	if cfg.auto {
		fmt.Println("Opening the browser; the captcha and the search are handled automatically.")
	} else {
		fmt.Println("Opening the browser. Tick \"I'm not a robot\" and press Search.")
	}

	if _, err := chromedp.Call(ctx, network.Enable, network.EnableParams{}); err != nil {
		return nil, fmt.Errorf("enable network events: %w", err)
	}

	if err := chromedp.Do(ctx, chromedp.Navigate(target)); err != nil {
		return nil, fmt.Errorf("open page: %w", err)
	}

	ensureFormLoaded(ctx)

	if cfg.lang != "" {
		setLanguage(ctx, cfg.lang)
	}

	if cfg.auto {
		go autoSubmit(ctx)
	}

	select {
	case r := <-results:
		if r.err != nil {
			return nil, fmt.Errorf("read API response: %w", r.err)
		}

		return r.body, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("no response within %s", cfg.timeout)
		}

		return nil, errors.New("the browser was closed before the response arrived")
	}
}

// ensureFormLoaded reloads the page until the search form shows up. Right after
// Chrome starts (especially with a fresh profile) it can reset its certificate
// verifier, which aborts the site's scripts with net::ERR_CERT_VERIFIER_CHANGED
// and leaves a blank page. Navigate is not reused for the retry: the target URL
// differs only in the fragment, so it would not reload the document.
func ensureFormLoaded(ctx context.Context) {
	const attempts = 3

	for i := 1; ; i++ {
		if formShown(ctx, 8*time.Second) || ctx.Err() != nil {
			return
		}

		if i == attempts {
			fmt.Println("The search form did not appear; reload the page in the browser (⌘R).")
			return
		}

		fmt.Println("The page did not load, reloading…")

		if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
			return
		}
	}
}

// formShown waits up to d for the application number field to appear.
func formShown(ctx context.Context, d time.Duration) bool {
	deadline := time.Now().Add(d)

	for {
		// Errors are expected while the document is being replaced; retry.
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`!!document.querySelector('input[name="number"]')`))
		if err == nil && ok {
			return true
		}

		if time.Now().After(deadline) {
			return false
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// setLanguageJS switches the site's AngularJS $translate service. It drives
// both the page texts and the "language" header that the site adds to every
// API request, so the server answers in that language too.
const setLanguageJS = `((lang) => {
	const el = document.querySelector('[ng-controller]') || document.body;
	const inj = window.angular && angular.element(el).injector();
	if (!inj) return false;
	inj.get('$rootScope').$apply(() => inj.get('$translate').use(lang));
	return true;
})(%q)`

// setLanguage switches the page and API language. The search form ignores the
// "language" URL parameter (only the #/exLinkParser route applies it) and the
// site does not remember the choice, so every visit starts in ka-ge.
func setLanguage(ctx context.Context, lang string) {
	ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](fmt.Sprintf(setLanguageJS, lang)))
	if err != nil || !ok {
		fmt.Printf("Could not switch the language to %s; the response will be in Georgian.\n", lang)
		return
	}

	// The captcha widget is re-created when the language changes; let it.
	sleepCtx(ctx, time.Second)
}

const (
	// captchaFrameJS returns the position of the reCAPTCHA checkbox widget.
	captchaFrameJS = `(() => {
		const f = document.querySelector('iframe[src*="/recaptcha/api2/anchor"]');
		if (!f) return null;
		const r = f.getBoundingClientRect();
		return r.width > 0 ? {x: r.left, y: r.top} : null;
	})()`

	// captchaStateJS reports the length of the captcha token (-1 when the form
	// is gone) and whether Google shows a picture challenge.
	captchaStateJS = `(() => {
		const t = document.querySelector('textarea[name="g-recaptcha-response"]');
		const b = document.querySelector('iframe[src*="/recaptcha/api2/bframe"]');
		return {token: t ? t.value.length : -1, challenge: !!b && getComputedStyle(b).visibility === 'visible'};
	})()`

	// submitJS presses the button of the form that holds the number field.
	submitJS = `(() => {
		const i = document.querySelector('input[name="number"]');
		const b = i && i.form && i.form.querySelector('button');
		if (b) b.click();
		return !!b;
	})()`
)

type point struct{ X, Y float64 }

type captchaState struct {
	Token     int  `json:"token"`
	Challenge bool `json:"challenge"`
}

// autoSubmit ticks the reCAPTCHA checkbox and presses Search as soon as the
// captcha token is there. If Google shows a picture challenge instead, the user
// solves it and the search is still sent automatically. Failures are not fatal:
// the user can always finish by hand in the window.
func autoSubmit(ctx context.Context) {
	if _, ok := waitCaptcha(ctx, 15*time.Second); !ok {
		if ctx.Err() == nil {
			fmt.Println("Captcha not found; tick it and press Search manually.")
		}

		return
	}

	// Give the widget's own script a moment to start inside the iframe, or the
	// click is lost. Read the position again afterwards: the widget may have
	// been re-created meanwhile (e.g. after a language switch).
	if !sleepCtx(ctx, 1500*time.Millisecond) {
		return
	}

	box, ok := waitCaptcha(ctx, 5*time.Second)
	if !ok {
		return
	}

	// The checkbox is 28×28 px at (13, 23) inside the 304×78 widget.
	if err := chromedp.Do(ctx, chromedp.MouseClickXY(box.X+27, box.Y+37)); err != nil {
		return
	}

	submitted, toldChallenge := false, false

	for sleepCtx(ctx, 500*time.Millisecond) {
		st, err := chromedp.Run(ctx, chromedp.Evaluate[captchaState](captchaStateJS))
		if err != nil {
			continue
		}

		switch {
		case st.Token > 0 && !submitted:
			ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](submitJS))
			submitted = err == nil && ok
		case st.Token == 0 && submitted:
			// The page resets the captcha after a failed search; send the
			// search again once the user ticks it anew.
			submitted = false
		case st.Challenge && !toldChallenge:
			fmt.Println("Google asks to solve a picture challenge; solve it in the browser window and the search is sent automatically.")

			toldChallenge = true
		}
	}
}

// waitCaptcha waits up to d for the reCAPTCHA widget and returns its position.
func waitCaptcha(ctx context.Context, d time.Duration) (point, bool) {
	deadline := time.Now().Add(d)

	for time.Now().Before(deadline) {
		p, err := chromedp.Run(ctx, chromedp.Evaluate[*point](captchaFrameJS))
		if err == nil && p != nil {
			return *p, true
		}

		if !sleepCtx(ctx, 300*time.Millisecond) {
			break
		}
	}

	return point{}, false
}

// sleepCtx waits for d and reports false if ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

type document struct {
	Name      string
	TimeStamp string
}

type application struct {
	Number    string
	Person    string
	Service   string
	Status    string
	StatusID  string
	StartDate string
	EndDate   string
	Documents []document
}

func parseApplication(raw []byte) (*application, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode API response: %w", err)
	}

	app := &application{
		Number:    firstString(m, "documentNumber", "number"),
		Person:    strings.TrimSpace(str(m["firstName"]) + " " + str(m["lastName"])),
		Service:   firstString(m, "serviceName", "requestType.name", "applicationType.name"),
		Status:    firstString(m, "status.name", "status"),
		StatusID:  firstString(m, "statusID", "status.id"),
		StartDate: str(m["startDate"]),
		EndDate:   str(m["endDate"]),
	}

	if docs, ok := m["documents"].([]any); ok {
		for _, d := range docs {
			dm, ok := d.(map[string]any)
			if !ok {
				continue
			}

			app.Documents = append(app.Documents, document{
				Name:      firstString(dm, "name", "documentType.name", "fileName", "description"),
				TimeStamp: str(dm["timeStamp"]),
			})
		}
	}

	return app, nil
}

func (a *application) print(w io.Writer) {
	fmt.Fprintln(w)
	line := func(label, v string) {
		if v != "" {
			fmt.Fprintf(w, "%-14s %s\n", label+":", v)
		}
	}

	line("Application", a.Number)
	line("Applicant", a.Person)
	line("Service", a.Service)
	line("Status", a.Status)
	line("Filed", humanDate(a.StartDate))
	// The site labels it "date of issue", but for a pending application it
	// holds the deadline: exactly 30 days after filing, at 00:00.
	line("Decision due", humanDate(a.EndDate))

	if len(a.Documents) > 0 {
		fmt.Fprintln(w, "Documents:")

		for _, d := range a.Documents {
			fmt.Fprintf(w, "  • %s %s\n", humanDate(d.TimeStamp), d.Name)
		}
	}
}

// humanDate turns the API's "2026-11-10T17:48:00" into "10.11.2026 17:48",
// dropping a midnight time. Unknown formats are returned unchanged.
func humanDate(s string) string {
	for _, layout := range []string{"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02"} {
		t, err := time.Parse(layout, s)
		if err != nil {
			continue
		}

		if t.Hour() == 0 && t.Minute() == 0 {
			return t.Format("02.01.2006")
		}

		return t.Format("02.01.2006 15:04")
	}

	return s
}

// fingerprint captures the parts of the application whose change is worth a
// notification.
//
// It avoids texts that depend on -lang (the server translates the status and
// the document descriptions), so switching the language is not a "change".
func (a *application) fingerprint() string {
	var b strings.Builder

	b.WriteString(a.statusKey())
	b.WriteString("|")
	b.WriteString(a.EndDate)

	for _, d := range a.Documents {
		b.WriteString("|")
		b.WriteString(d.TimeStamp)
	}

	return b.String()
}

// statusKey identifies the status regardless of the response language.
func (a *application) statusKey() string {
	if a.StatusID != "" {
		return a.StatusID
	}

	return a.Status
}

func loadPrevious(path string) (*application, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return parseApplication(raw)
}

// firstString returns the first non-empty string found under the given
// dot-separated keys.
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		var cur any = m

		for part := range strings.SplitSeq(k, ".") {
			mm, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}

			cur = mm[part]
		}

		if s := str(cur); s != "" {
			return s
		}
	}

	return ""
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		// %v would print 1234567890 as 1.001194585e+09.
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return fmt.Sprintf("%v", t)
	default:
		return "" // objects are handled via explicit nested keys
	}
}

func prettyJSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}

	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return raw
	}

	return out
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' {
			return r
		}

		return '_'
	}, s)
}

func notify(title, msg string) {
	if runtime.GOOS != "darwin" {
		return
	}

	script := fmt.Sprintf("display notification %q with title %q sound name \"Glass\"", msg, title)
	_ = exec.Command("osascript", "-e", script).Run()
}
