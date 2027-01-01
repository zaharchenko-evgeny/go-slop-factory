package trackerkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// maxListDepth bounds the nested lists of a readable value; anything deeper is written inline.
const maxListDepth = 8

// FormatValue writes v for people: a nested Markdown list instead of JSON, under a bold label if
// there is one. ParseValue reads the same value back. The text never carries a factory marker.
func FormatValue(label string, v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	var b strings.Builder
	inline, block := formatNode(v, 0)
	if label != "" {
		b.WriteString("**" + label + ":**")
		if inline != "" {
			b.WriteString(" ")
		} else {
			b.WriteString("\n\n")
		}
	}
	b.WriteString(inline + strings.Join(block, "\n"))
	return escapeMarkers(b.String()), nil
}

// formatNode returns v as text for the current line, or as the lines of a block below it.
func formatNode(v any, depth int) (inline string, block []string) {
	add := func(head, text string, lines []string) {
		if text != "" {
			head += " " + text
		}
		block = append(block, head)
		for _, l := range lines {
			block = append(block, "  "+l)
		}
	}
	switch t := v.(type) {
	case string:
		if strings.Contains(t, "\n") && !hasControl(t) {
			for _, l := range strings.Split(t, "\n") {
				if l != "" {
					l = " " + l
				}
				block = append(block, ">"+l)
			}
			return "", block
		}
		if needsQuotes(t) || json.Valid([]byte(t)) {
			return compactJSON(t), nil
		}
		return t, nil
	case map[string]any:
		if len(t) == 0 || depth >= maxListDepth {
			return compactJSON(t), nil
		}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			name := k
			if needsQuotes(k) || strings.Contains(k, "\n") || strings.Contains(k, ":**") {
				name = compactJSON(k)
			}
			text, lines := formatNode(t[k], depth+1)
			add("- **"+name+":**", text, lines)
		}
		return "", block
	case []any:
		if len(t) == 0 || depth >= maxListDepth {
			return compactJSON(t), nil
		}
		for i, item := range t {
			text, lines := formatNode(item, depth+1)
			if lines == nil {
				add("-", text, nil)
			} else {
				add(fmt.Sprintf("- %d:", i+1), "", lines)
			}
		}
		return "", block
	}
	return compactJSON(v), nil
}

// needsQuotes reports whether s would not survive as plain text at the start of a line or a list item.
func needsQuotes(s string) bool {
	return s == "" || s != strings.TrimSpace(s) || strings.ContainsAny(s[:1], "\"*>#-+") || hasControl(s)
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' })
}

func compactJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // v was decoded from JSON
	return strings.TrimSpace(b.String())
}

var escapedMarkerRe = regexp.MustCompile(`&(amp;)?((?:amp;)*)lt;!--`)

// escapeMarkers hides "<!--" from the marker search of the trackers; unescapeMarkers reverses it.
func escapeMarkers(s string) string {
	s = escapedMarkerRe.ReplaceAllString(s, "&amp;${1}${2}lt;!--")
	return strings.ReplaceAll(s, "<!--", "&lt;!--")
}

func unescapeMarkers(s string) string {
	return escapedMarkerRe.ReplaceAllStringFunc(s, func(m string) string {
		if rest, ok := strings.CutPrefix(m, "&amp;"); ok {
			return "&" + rest
		}
		return "<!--"
	})
}

// ParseValue reads the value FormatValue wrote under label, also after a person edited it. ok is
// false when body does not start with the label.
func ParseValue(label, body string) (v any, ok bool, err error) {
	rest, ok := strings.CutPrefix(strings.ReplaceAll(body, "\r\n", "\n"), "**"+label+":**")
	if !ok {
		return nil, false, nil
	}
	rest, _, _ = strings.Cut(rest, "<!-- factory:")
	inline, rest, _ := strings.Cut(unescapeMarkers(rest), "\n")
	var p valueParser
	for _, l := range strings.Split(rest, "\n") {
		if text := strings.TrimLeft(l, " \t"); text != "" {
			p.lines = append(p.lines, valueLine{indent: len(l) - len(text), text: text})
		}
	}
	v, err = p.node(strings.TrimSpace(inline), -1)
	if err == nil && len(p.lines) > 0 {
		err = fmt.Errorf("unexpected line %q", p.lines[0].text)
	}
	return v, true, err
}

type valueLine struct {
	indent int
	text   string
}

// valueParser consumes lines from the front.
type valueParser struct{ lines []valueLine }

// node reads the value of a label: inline, or the block indented deeper than parent.
func (p *valueParser) node(inline string, parent int) (any, error) {
	if inline != "" {
		return parseScalar(inline), nil
	}
	if len(p.lines) == 0 || p.lines[0].indent <= parent {
		return nil, fmt.Errorf("a label has no value")
	}
	if strings.HasPrefix(p.lines[0].text, ">") {
		return p.quote(), nil
	}
	return p.list()
}

func (p *valueParser) quote() string {
	var out []string
	for len(p.lines) > 0 && strings.HasPrefix(p.lines[0].text, ">") {
		out = append(out, strings.TrimPrefix(p.lines[0].text[1:], " "))
		p.lines = p.lines[1:]
	}
	return strings.Join(out, "\n")
}

// list reads the items of one indent: a map when they start with a bold label, else a list.
func (p *valueParser) list() (any, error) {
	indent := p.lines[0].indent
	items, fields := []any{}, map[string]any{}
	for len(p.lines) > 0 && p.lines[0].indent == indent {
		line := p.lines[0].text
		text, ok := strings.CutPrefix(line, "- ")
		if !ok {
			if text, ok = strings.CutPrefix(line, "* "); !ok {
				return nil, fmt.Errorf("line %q is not a list item", line)
			}
		}
		p.lines = p.lines[1:]
		text = strings.TrimSpace(text)
		key, value, isField, err := cutField(text)
		if err != nil {
			return nil, err
		}
		if !isField {
			value = text
			if len(p.lines) > 0 && p.lines[0].indent > indent {
				value = ""
			}
		}
		v, err := p.node(value, indent)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", line, err)
		}
		if isField {
			fields[key] = v
		} else {
			items = append(items, v)
		}
		if len(fields) > 0 && len(items) > 0 {
			return nil, fmt.Errorf("line %q mixes labeled and plain list items", line)
		}
	}
	if len(fields) > 0 {
		return fields, nil
	}
	return items, nil
}

// cutField splits "**key:** value".
func cutField(text string) (key, value string, ok bool, err error) {
	rest, ok := strings.CutPrefix(text, "**")
	if !ok {
		return "", "", false, nil
	}
	if strings.HasPrefix(rest, `"`) {
		dec := json.NewDecoder(strings.NewReader(rest))
		if err := dec.Decode(&key); err != nil {
			return "", "", false, fmt.Errorf("label in %q: %w", text, err)
		}
		rest = rest[dec.InputOffset():]
	} else if i := strings.Index(rest, ":**"); i >= 0 {
		key, rest = rest[:i], rest[i:]
	}
	value, ok = strings.CutPrefix(rest, ":**")
	if !ok {
		return "", "", false, fmt.Errorf("line %q has no closing \":**\"", text)
	}
	return key, strings.TrimSpace(value), true, nil
}

func parseScalar(text string) any {
	var v any
	if json.Unmarshal([]byte(text), &v) == nil {
		return v
	}
	return text
}
