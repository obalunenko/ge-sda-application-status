package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/obalunenko/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintVersion(t *testing.T) {
	var buf strings.Builder

	require.NoError(t, printVersion(&buf))

	out := buf.String()

	for _, tt := range []struct {
		field, value string
	}{
		{"app_name:", version.GetAppName()},
		{"version:", version.GetVersion()},
		{"short_commit:", version.GetShortCommit()},
		{"commit:", version.GetCommit()},
		{"build_date:", version.GetBuildDate()},
		{"goversion:", version.GetGoVersion()},
	} {
		t.Run(tt.field, func(t *testing.T) {
			assert.Regexp(t, `\| `+tt.field+` +`+regexp.QuoteMeta(tt.value)+` +\|`, out)
		})
	}
}
