package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// OMap is a JSON object that keeps its keys in the order they came, as a
// JavaScript object does, so the installer changes Claude's settings files
// only where it means to.
type OMap struct {
	keys []string
	vals map[string]any
}

func NewOMap() *OMap { return &OMap{vals: map[string]any{}} }

func (m *OMap) Get(k string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.vals[k]
	return v, ok
}

// Set keeps the key where it is, or adds it at the end.
func (m *OMap) Set(k string, v any) {
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

func (m *OMap) Delete(k string) {
	if _, ok := m.vals[k]; !ok {
		return
	}
	delete(m.vals, k)
	for i, x := range m.keys {
		if x == k {
			m.keys = append(m.keys[:i:i], m.keys[i+1:]...)
			break
		}
	}
}

func (m *OMap) Keys() []string { return append([]string(nil), m.keys...) }

func (m *OMap) Len() int { return len(m.keys) }

func (m *OMap) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range m.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := writeJSONValue(&buf, k); err != nil {
			return nil, err
		}
		buf.WriteByte(':')
		if err := writeJSONValue(&buf, m.vals[k]); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func writeJSONValue(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case rawString:
		buf.WriteString(string(x))
		return nil
	case *OMap:
		b, err := x.MarshalJSON()
		if err != nil {
			return err
		}
		buf.Write(b)
		return nil
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeJSONValue(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	}
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false) // as JSON.stringify writes them
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
	return nil
}

// CompactJSON is JSON.stringify(v).
func CompactJSON(v any) string {
	var buf bytes.Buffer
	if err := writeJSONValue(&buf, v); err != nil {
		return ""
	}
	return buf.String()
}

// ParseOrdered reads JSON keeping the order of object keys and the exact text of numbers.
func ParseOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := parseOrderedValue(dec, data)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after the JSON value")
	}
	return v, nil
}

// rawString is a string kept as its JSON text: one with half of a UTF-16
// surrogate pair (JavaScript writes those, from a cut emoji), which a Go
// string cannot hold and would write back as U+FFFD.
type rawString string

func parseOrderedValue(dec *json.Decoder, data []byte) (any, error) {
	at := int(dec.InputOffset())
	for at < len(data) && bytes.IndexByte([]byte(" \t\r\n,:"), data[at]) >= 0 {
		at++
	}
	if at < len(data) && data[at] == '"' {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		if loneSurrogate(raw) {
			return rawString(raw), nil
		}
		var text string
		err := json.Unmarshal(raw, &text)
		return text, err
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil // string, json.Number, bool or nil
	}
	switch d {
	case '{':
		m := NewOMap()
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := kt.(string)
			v, err := parseOrderedValue(dec, data)
			if err != nil {
				return nil, err
			}
			m.Set(key, v)
		}
		_, err := dec.Token()
		return m, err
	case '[':
		list := []any{}
		for dec.More() {
			v, err := parseOrderedValue(dec, data)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	return nil, fmt.Errorf("unexpected %v", d)
}

// loneSurrogate: the JSON text of a string escapes half of a surrogate pair.
func loneSurrogate(raw []byte) bool {
	half := func(i int) uint64 { // the \uXXXX at i, or 0
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0
		}
		n, _ := strconv.ParseUint(string(raw[i+2:i+6]), 16, 32)
		return n
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		switch n := half(i); {
		case n >= 0xD800 && n < 0xDC00:
			if low := half(i + 6); low < 0xDC00 || low >= 0xE000 {
				return true
			}
			i += 11
		case n >= 0xDC00 && n < 0xE000:
			return true
		default:
			i++ // the escaped character
		}
	}
	return false
}

// cloneJSON copies a value read by ParseOrdered.
func cloneJSON(v any) any {
	switch x := v.(type) {
	case *OMap:
		c := NewOMap()
		for _, k := range x.keys {
			c.Set(k, cloneJSON(x.vals[k]))
		}
		return c
	case []any:
		c := make([]any, len(x))
		for i, e := range x {
			c[i] = cloneJSON(e)
		}
		return c
	}
	return v
}

// omap builds an ordered object from key, value pairs.
func omap(pairs ...any) *OMap {
	m := NewOMap()
	for i := 0; i+1 < len(pairs); i += 2 {
		m.Set(pairs[i].(string), pairs[i+1])
	}
	return m
}
