package ui

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// instanceRowFieldClass classifies every statedb.InstanceRow field for the
// watcher's structural compare (#3425 review N2). A structural field change
// must force a full reload; an observation field is applied in place. Adding
// a field to InstanceRow fails TestIssue3425_InstanceRowFieldsClassified
// until it is listed here and handled in instanceRowsStructurallyEqual.
var instanceRowFieldClass = map[string]string{
	"ID":                  "structural",
	"Title":               "structural",
	"ProjectPath":         "structural",
	"GroupPath":           "structural",
	"Order":               "structural",
	"Command":             "structural",
	"Wrapper":             "structural",
	"Tool":                "structural",
	"Status":              "observation",
	"TmuxSession":         "structural",
	"CreatedAt":           "structural",
	"LastAccessed":        "observation",
	"ParentSessionID":     "structural",
	"IsConductor":         "structural",
	"NoTransitionNotify":  "structural",
	"TmuxSocketName":      "structural",
	"TitleLocked":         "structural",
	"AutoName":            "structural",
	"AutoNameDescription": "structural",
	"WorktreePath":        "structural",
	"WorktreeRepo":        "structural",
	"WorktreeBranch":      "structural",
	"Account":             "structural",
	"Pin":                 "structural",
	"ToolData":            "structural", // per-key: see toolDataStructurallyEqual
	"ArchivedAt":          "structural",
}

func TestIssue3425_InstanceRowFieldsClassified(t *testing.T) {
	typ := reflect.TypeOf(statedb.InstanceRow{})
	seen := make(map[string]bool, typ.NumField())
	base := statedb.InstanceRow{
		ID: "id", Title: "t", ProjectPath: "/p", GroupPath: "g", Tool: "claude",
		Status: "idle", CreatedAt: time.Unix(1000, 0), LastAccessed: time.Unix(2000, 0),
		ToolData: json.RawMessage(`{"k":"v"}`),
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		seen[f.Name] = true
		class, ok := instanceRowFieldClass[f.Name]
		if !ok {
			t.Errorf("statedb.InstanceRow.%s is not classified: add it to instanceRowFieldClass and decide in instanceRowsStructurallyEqual whether it is structural (forces a full reload) or an observation (applied in place)", f.Name)
			continue
		}
		changed := base
		mutateField(t, reflect.ValueOf(&changed).Elem().Field(i), f)
		got := instanceRowsStructurallyEqual(&base, &changed)
		switch class {
		case "structural":
			require.Falsef(t, got, "structural field %s changed but instanceRowsStructurallyEqual still reports equal", f.Name)
		case "observation":
			require.Truef(t, got, "observation field %s changed but instanceRowsStructurallyEqual reports a structural change", f.Name)
		default:
			t.Fatalf("bad class %q for %s", class, f.Name)
		}
	}
	for name := range instanceRowFieldClass {
		if !seen[name] {
			t.Errorf("instanceRowFieldClass lists %s, which statedb.InstanceRow no longer has", name)
		}
	}
}

// mutateField sets v to a value different from its current one.
func mutateField(t *testing.T, v reflect.Value, f reflect.StructField) {
	t.Helper()
	switch {
	case f.Type == reflect.TypeOf(time.Time{}):
		v.Set(reflect.ValueOf(v.Interface().(time.Time).Add(time.Hour)))
	case f.Type == reflect.TypeOf(json.RawMessage(nil)):
		v.Set(reflect.ValueOf(json.RawMessage(`{"k":"changed"}`)))
	case v.Kind() == reflect.String:
		v.SetString(v.String() + "-changed")
	case v.Kind() == reflect.Bool:
		v.SetBool(!v.Bool())
	case v.Kind() >= reflect.Int && v.Kind() <= reflect.Int64:
		v.SetInt(v.Int() + 1)
	default:
		t.Fatalf("mutateField: no mutation for InstanceRow.%s (%s); extend mutateField", f.Name, f.Type)
	}
}
