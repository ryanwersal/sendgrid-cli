package output

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"unicode"

	"gopkg.in/yaml.v3"
)

func Envelope(data, meta any) map[string]any {
	return map[string]any{"schema_version": "1", "data": data, "meta": meta}
}
func Write(w io.Writer, value any, format string, compact bool) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		if !compact {
			b, err = json.MarshalIndent(value, "", "  ")
			if err != nil {
				return err
			}
		}
		_, err = fmt.Fprintln(w, string(b))
		return err
	case "yaml":
		var node yaml.Node
		if err = yaml.Unmarshal(b, &node); err != nil {
			return err
		}
		enc := yaml.NewEncoder(w)
		enc.SetIndent(2)
		defer enc.Close()
		return enc.Encode(&node)
	case "table":
		var plain map[string]any
		decoder := json.NewDecoder(strings.NewReader(string(b)))
		decoder.UseNumber()
		if err = decoder.Decode(&plain); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		var flatten func(string, any)
		flatten = func(path string, v any) {
			if object, ok := v.(map[string]any); ok && len(object) > 0 {
				keys := make([]string, 0, len(object))
				for key := range object {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					flatten(path+"."+key, object[key])
				}
				return
			}
			encoded, _ := json.Marshal(v)
			fmt.Fprintf(tw, "%s\t%s\n", safe(path), safe(string(encoded)))
		}
		flatten("data", plain["data"])
		flatten("meta", plain["meta"])
		return tw.Flush()
	default:
		return fmt.Errorf("unsupported output format")
	}
}
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return ' '
		}
		return r
	}, s)
}
