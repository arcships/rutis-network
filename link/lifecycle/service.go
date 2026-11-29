package lifecycle

import (
	"context"
	"errors"
	"github.com/arcships/rutis/go/rutis"
	"reflect"
	"strings"
)

// The v0.23 Go SDK does not expose the effective isolation map. Fail closed
// if its representation changes, following the libp2p row control.
func Isolated(row *rutis.Ctx, name string) bool {
	if name == "" || strings.ContainsAny(name, "#:\x00\r\n") || strings.HasPrefix(name, "rutis/") {
		return false
	}
	v := reflect.ValueOf(row).Elem().FieldByName("row")
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return false
	}
	labels := v.Elem().FieldByName("isolate")
	if !labels.IsValid() || labels.Type() != reflect.TypeFor[map[string]string]() {
		return false
	}
	label := labels.MapIndex(reflect.ValueOf(name))
	return label.IsValid() && label.String() != ""
}
func Bind(row *rutis.Ctx, name string) (*Row, error) {
	r := New()
	if name != "" {
		if !Isolated(row, name) {
			return nil, errors.New("lifecycleService requires a local isolate")
		}
		row.Provide(name, r.Control())
	}
	row.Effect(func(context.Context) error { r.End(); return nil })
	return r, nil
}
