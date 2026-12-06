package session

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestUserConfigTOMLTags_NumericFieldsUseOmitzero is a guard for the bug class
// behind #3419 rework F1: BurntSushi/toml's omitempty never omits a zero
// int/uint/float, so such a field tagged omitempty writes "x = 0" into every
// saved config.toml (and, in a non-comparable struct, forces the whole
// section header). Every non-pointer numeric field reachable from UserConfig
// must carry omitzero. Pointer numerics (*int) are fine with omitempty.
func TestUserConfigTOMLTags_NumericFieldsUseOmitzero(t *testing.T) {
	var bad []string
	seen := map[reflect.Type]bool{}
	var walk func(rt reflect.Type, path string)
	walk = func(rt reflect.Type, path string) {
		for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice || rt.Kind() == reflect.Array || rt.Kind() == reflect.Map {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct || seen[rt] {
			return
		}
		seen[rt] = true
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if !f.IsExported() {
				continue
			}
			tag, ok := f.Tag.Lookup("toml")
			if !ok || tag == "-" {
				continue
			}
			parts := strings.Split(tag, ",")
			name := parts[0]
			if name == "" {
				name = f.Name
			}
			fieldPath := path + "." + name
			switch f.Type.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
				reflect.Float32, reflect.Float64:
				hasOmitzero := false
				for _, o := range parts[1:] {
					if o == "omitzero" {
						hasOmitzero = true
					}
				}
				if !hasOmitzero {
					bad = append(bad, fieldPath+" ("+rt.Name()+"."+f.Name+" "+f.Type.String()+", tag "+tag+")")
				}
			default:
				walk(f.Type, fieldPath)
			}
		}
	}
	walk(reflect.TypeOf(UserConfig{}), "config")
	if len(bad) > 0 {
		t.Errorf("numeric TOML fields without omitzero write \"= 0\" on every save; use omitzero:\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestSaveUserConfig_PartialSectionsDoNotWriteZeroInts checks the runtime
// effect for sections that the zero-value test cannot see: once a sibling
// field is set, a zero int tagged omitempty is written as "x = 0".
func TestSaveUserConfig_PartialSectionsDoNotWriteZeroInts(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	isolateConfigHomeXDG(t)

	claim := true
	cfg := &UserConfig{
		Performance: PerformanceSettings{ClaimPolling: &claim},
		Remotes:     map[string]RemoteConfig{"box": {Host: "user@box"}},
		Providers:   map[string]ProviderConfig{"cloud": {Command: "cloud-provider"}},
		Web:         WebSettings{AllowedHosts: []string{"deck.example"}},
	}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), "= 0") {
			t.Errorf("unset int written to config.toml: %q\nFull content:\n%s", strings.TrimSpace(line), raw)
		}
	}
}
