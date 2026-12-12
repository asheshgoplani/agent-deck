package fleet

// Moved from internal/obs/fleet/privacy.go: the privacy field walk is used
// only by the golden privacy tests.

import (
	"reflect"
	"strings"
	"time"
)

// FieldClass is one field of the snapshot and its privacy class.
type FieldClass struct {
	// Path is the field's JSON path, "sessions[].usage.today.input".
	Path  string
	Class string
}

// PrivacyFields lists every field of Snapshot, depth first in declaration
// order, with its `privacy` tag ("" when a field has none). The golden
// privacy test compares this list with a reviewed file.
func PrivacyFields() []FieldClass {
	var out []FieldClass
	walkPrivacy(reflect.TypeOf(Snapshot{}), "", &out)
	return out
}

var timeType = reflect.TypeOf(time.Time{})

func walkPrivacy(rt reflect.Type, prefix string, out *[]FieldClass) {
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			if ft.Kind() == reflect.Slice {
				path += "[]"
			}
			ft = ft.Elem()
		}
		*out = append(*out, FieldClass{Path: path, Class: f.Tag.Get("privacy")})
		if ft.Kind() == reflect.Struct && ft != timeType {
			walkPrivacy(ft, path, out)
		}
	}
}
