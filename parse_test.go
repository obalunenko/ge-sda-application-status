package main

import (
	"os"
	"testing"
)

func TestParse(t *testing.T) {
	raw := []byte(`{"documentNumber":1234567890,"status":"Pending","firstName":"A","lastName":"B","serviceName":"Residence permit","startDate":"2026-10-01","endDate":null,"documents":[{"description":"Decision","fileType":"pdf","timeStamp":"2026-11-20 10:00"}]}`)
	app, err := parseApplication(raw)
	if err != nil {
		t.Fatal(err)
	}
	app.print(os.Stdout)
	if app.Number != "1234567890" || app.Status != "Pending" || len(app.Documents) != 1 || app.Documents[0].Name != "Decision" {
		t.Fatalf("bad parse: %+v", app)
	}
	if a, _ := parseApplication([]byte(`null`)); a.Status != "" {
		t.Fatal("null should give empty status")
	}
}

func TestIsAPIURL(t *testing.T) {
	for u, want := range map[string]bool{
		"https://servicesapi.sda.gov.ge/api/externalApplication?number=1&code=2": true,
		"https://servicesapi.sda.gov.ge/api/externalApplication-post":            false,
		"https://services.sda.gov.ge/api/externalApplication":                    false,
	} {
		if got := isAPIURL(u); got != want {
			t.Errorf("%s: got %v", u, got)
		}
	}
}

func TestHumanDate(t *testing.T) {
	for in, want := range map[string]string{
		"2026-11-10T17:48:00":       "10.11.2026 17:48",
		"2026-12-10T00:00:00":       "10.12.2026",
		"2026-11-11T09:12:00.123":   "11.11.2026 09:12",
		"2026-11-11T09:12:00+04:00": "11.11.2026 09:12",
		"2026-10-01":                "01.10.2026",
		"":                          "",
		"soon":                      "soon",
	} {
		if got := humanDate(in); got != want {
			t.Errorf("humanDate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFingerprintIgnoresLanguage(t *testing.T) {
	ka := []byte(`{"status":"დასკვნის მომზადება","statusID":"7","endDate":"2026-12-10T00:00:00","documents":[{"description":"მოქალაქის განცხადება","timeStamp":"2026-11-11T09:12:00"}]}`)
	ru := []byte(`{"status":"Подготовка заключения","statusID":"7","endDate":"2026-12-10T00:00:00","documents":[{"description":"Заявление гражданина","timeStamp":"2026-11-11T09:12:00"}]}`)
	next := []byte(`{"status":"Подготовка заключения","statusID":"8","endDate":"2026-12-10T00:00:00","documents":[{"description":"Заявление гражданина","timeStamp":"2026-11-11T09:12:00"}]}`)

	a, _ := parseApplication(ka)
	b, _ := parseApplication(ru)
	c, _ := parseApplication(next)

	if a.fingerprint() != b.fingerprint() {
		t.Errorf("language switch must not count as a change: %q vs %q", a.fingerprint(), b.fingerprint())
	}

	if b.fingerprint() == c.fingerprint() {
		t.Error("a new statusID must count as a change")
	}
}
