package output

import (
	"bytes"
	"strings"
	"testing"
)

func TestCoverageVisibleInEveryFormat(t *testing.T) {
	for _, format := range []string{"json", "yaml", "table"} {
		var out bytes.Buffer
		err := Write(&out, Envelope(map[string]int{"distinct_emails": 3}, map[string]any{"complete": false, "warnings": []string{"partial"}}), format, false)
		if err != nil || !strings.Contains(out.String(), "complete") || !strings.Contains(out.String(), "false") || !strings.Contains(out.String(), "partial") {
			t.Fatal(format, out.String(), err)
		}
	}
}
