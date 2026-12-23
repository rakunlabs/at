package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"unicode/utf8"
)

// ReplayBody is a buffered request body that several steps can read. Every
// reader gets its own copy of the position, so a second or parallel reader
// does not see an empty or torn body.
type ReplayBody struct {
	data []byte
	r    *bytes.Reader
}

func NewReplayBody(data []byte) *ReplayBody {
	return &ReplayBody{data: data, r: bytes.NewReader(data)}
}

func (b *ReplayBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *ReplayBody) Close() error               { return nil }

// Fork returns an independent reader over the same bytes.
func (b *ReplayBody) Fork() io.ReadCloser { return NewReplayBody(b.data) }

// String returns the body as text, for templates.
func (b *ReplayBody) String() string { return string(b.data) }

// MarshalJSON shows the body as text in previews and run history.
func (b *ReplayBody) MarshalJSON() ([]byte, error) {
	if !utf8.Valid(b.data) {
		return json.Marshal(fmt.Sprintf("[binary body, %d bytes]", len(b.data)))
	}
	return json.Marshal(string(b.data))
}

// isolateInputs copies the containers of a step's input. Steps running at the
// same time share upstream results, and a script may modify its input: two
// goroutines writing one Go map end the whole process.
func isolateInputs(inputs map[string]any) map[string]any {
	out := make(map[string]any, len(inputs))
	for k, v := range inputs {
		out[k] = isolateValue(v, 0)
	}
	return out
}

func isolateValue(v any, depth int) any {
	if depth > 64 {
		return v
	}
	switch val := v.(type) {
	case nil, string, bool, float64, int, int64, []byte:
		return v
	case *ReplayBody:
		return val.Fork()
	case map[string]any:
		if val == nil {
			return v
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = isolateValue(item, depth+1)
		}
		return out
	case []any:
		if val == nil {
			return v
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = isolateValue(item, depth+1)
		}
		return out
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		for it := rv.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), isolateReflect(it.Value(), depth+1))
		}
		return out.Interface()
	case reflect.Slice:
		if rv.IsNil() || rv.Type().Elem().Kind() == reflect.Uint8 {
			return v
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := range rv.Len() {
			out.Index(i).Set(isolateReflect(rv.Index(i), depth+1))
		}
		return out.Interface()
	}
	return v
}

func isolateReflect(v reflect.Value, depth int) reflect.Value {
	if v.Kind() == reflect.Interface && v.IsNil() {
		return v
	}
	return reflect.ValueOf(isolateValue(v.Interface(), depth))
}
