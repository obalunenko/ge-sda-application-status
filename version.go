package main

import (
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/obalunenko/version"
)

// printVersion writes the build information. obalunenko/version reads it from
// the binary itself (module version, VCS commit and time), so no -ldflags are
// needed: `go build` at a tag stamps v0.1.0, `go install …@v0.1.0` stamps the
// module version.
func printVersion(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', tabwriter.TabIndent)

	_, err := fmt.Fprintf(tw, `
| app_name:	%s	|
| version:	%s	|
| short_commit:	%s	|
| commit:	%s	|
| build_date:	%s	|
| goversion:	%s	|
        \   ^__^
         \  (oo)\_______
            (__)\       )\/\
                ||----w |
                ||     ||
`,
		version.GetAppName(),
		version.GetVersion(),
		version.GetShortCommit(),
		version.GetCommit(),
		version.GetBuildDate(),
		version.GetGoVersion())
	if err != nil {
		return fmt.Errorf("print version: %w", err)
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("print version: %w", err)
	}

	return nil
}
