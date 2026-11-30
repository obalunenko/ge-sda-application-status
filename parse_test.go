package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseApplication(t *testing.T) {
	t.Run("full response", func(t *testing.T) {
		// documentNumber is a JSON number on purpose: it must not turn into
		// 1.23456789e+09.
		raw := []byte(`{"documentNumber":1234567890,"status":"Pending","statusID":"7","firstName":"A","lastName":"B",
			"serviceName":"Residence permit","startDate":"2026-10-01","endDate":null,
			"documents":[{"description":"Decision","fileType":"pdf","timeStamp":"2026-11-20T10:00:00"}]}`)

		app, err := parseApplication(raw)
		require.NoError(t, err)

		assert.Equal(t, &application{
			Number:    "1234567890",
			Person:    "A B",
			Service:   "Residence permit",
			Status:    "Pending",
			StatusID:  "7",
			StartDate: "2026-10-01",
			Documents: []document{{Name: "Decision", TimeStamp: "2026-11-20T10:00:00"}},
		}, app)
	})

	t.Run("null response gives empty status", func(t *testing.T) {
		app, err := parseApplication([]byte(`null`))
		require.NoError(t, err)

		assert.Empty(t, app.Status)
	})

	t.Run("invalid JSON", func(t *testing.T) {
		_, err := parseApplication([]byte(`<html>`))

		assert.Error(t, err)
	})
}

func TestApplicationPrint(t *testing.T) {
	app := &application{
		Number:    "1234567890",
		Status:    "Pending",
		StartDate: "2026-11-10T17:48:00",
		EndDate:   "2026-12-10T00:00:00",
		Documents: []document{{Name: "Decision", TimeStamp: "2026-11-11T09:12:00"}},
	}

	var buf bytes.Buffer
	app.print(&buf)

	// Empty fields (applicant, service) are skipped.
	assert.Equal(t, "\n"+
		"Application:   1234567890\n"+
		"Status:        Pending\n"+
		"Filed:         10.11.2026 17:48\n"+
		"Decision due:  10.12.2026\n"+
		"Documents:\n"+
		"  • 11.11.2026 09:12 Decision\n", buf.String())
}

func TestIsAPIURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://servicesapi.sda.gov.ge/api/externalApplication?number=1&code=2", true},
		{"https://servicesapi.sda.gov.ge/api/externalApplication-post", false},
		{"https://services.sda.gov.ge/api/externalApplication", false},
		{"://bad url", false},
	}

	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			assert.Equal(t, tt.want, isAPIURL(tt.url))
		})
	}
}

func TestHumanDate(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"2026-11-10T17:48:00", "10.11.2026 17:48"},
		{"2026-12-10T00:00:00", "10.12.2026"},
		{"2026-11-11T09:12:00.123", "11.11.2026 09:12"},
		{"2026-11-11T09:12:00+04:00", "11.11.2026 09:12"},
		{"2026-10-01", "01.10.2026"},
		{"", ""},
		{"soon", "soon"},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, humanDate(tt.in))
		})
	}
}

func TestFingerprint(t *testing.T) {
	parse := func(t *testing.T, raw string) *application {
		t.Helper()

		app, err := parseApplication([]byte(raw))
		require.NoError(t, err)

		return app
	}

	// The same application as the server returns it for ka-ge and en-us.
	ka := parse(t, `{"status":"დასკვნის მომზადება","statusID":"7","endDate":"2026-12-10T00:00:00",
		"documents":[{"description":"მოქალაქის განცხადება","timeStamp":"2026-11-11T09:12:00"}]}`)
	en := parse(t, `{"status":"Opinion being prepared","statusID":"7","endDate":"2026-12-10T00:00:00",
		"documents":[{"description":"Citizen's application","timeStamp":"2026-11-11T09:12:00"}]}`)

	t.Run("language switch is not a change", func(t *testing.T) {
		assert.Equal(t, ka.fingerprint(), en.fingerprint())
	})

	t.Run("new statusID is a change", func(t *testing.T) {
		next := parse(t, `{"status":"Decision made","statusID":"8","endDate":"2026-12-10T00:00:00",
			"documents":[{"description":"Citizen's application","timeStamp":"2026-11-11T09:12:00"}]}`)

		assert.NotEqual(t, en.fingerprint(), next.fingerprint())
	})

	t.Run("new document is a change", func(t *testing.T) {
		next := parse(t, `{"status":"Opinion being prepared","statusID":"7","endDate":"2026-12-10T00:00:00",
			"documents":[{"description":"Citizen's application","timeStamp":"2026-11-11T09:12:00"},
			{"description":"Decision","timeStamp":"2026-12-01T12:00:00"}]}`)

		assert.NotEqual(t, en.fingerprint(), next.fingerprint())
	})

	t.Run("falls back to status text without statusID", func(t *testing.T) {
		a := parse(t, `{"status":"A"}`)
		b := parse(t, `{"status":"B"}`)

		assert.Equal(t, "A", a.statusKey())
		assert.NotEqual(t, a.fingerprint(), b.fingerprint())
	})
}

func TestDefaultDataDir(t *testing.T) {
	t.Run("SDA_DATA_DIR wins", func(t *testing.T) {
		t.Setenv("SDA_DATA_DIR", "/tmp/sda-data")

		assert.Equal(t, "/tmp/sda-data", defaultDataDir())
	})

	t.Run("user config dir otherwise", func(t *testing.T) {
		t.Setenv("SDA_DATA_DIR", "")

		cfgDir, err := os.UserConfigDir()
		require.NoError(t, err)

		assert.Equal(t, filepath.Join(cfgDir, "sda-status"), defaultDataDir())
	})
}
