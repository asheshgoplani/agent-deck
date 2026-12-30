package scripts

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCheckoutRetry(t *testing.T) {
	type step struct {
		ID, If, Uses string
		Timeout      int  `yaml:"timeout-minutes"`
		Continue     bool `yaml:"continue-on-error"`
		With         map[string]string
	}
	for _, file := range []string{"go-test.yml", "hooks-fd-macos.yml"} {
		data, err := os.ReadFile("../.github/workflows/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct{ Steps []step }
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatal(err)
		}
		pairs := 0
		for job, j := range workflow.Jobs {
			for i := 0; i < len(j.Steps); i++ {
				first := j.Steps[i]
				if !strings.HasPrefix(first.Uses, "actions/checkout@") {
					continue
				}
				if first.ID == "" || !first.Continue || first.Timeout != 3 || i+1 == len(j.Steps) {
					t.Errorf("%s %s: expected a bounded first checkout", file, job)
					continue
				}
				i++
				retry := j.Steps[i]
				if retry.If != "steps."+first.ID+".outcome == 'failure'" || retry.Continue || retry.Timeout != 3 || first.Uses != retry.Uses || !reflect.DeepEqual(first.With, retry.With) {
					t.Errorf("%s %s: retry must repeat only a failed checkout and propagate failure", file, job)
				}
				pairs++
			}
		}
		if pairs == 0 {
			t.Errorf("%s: no checkout pairs", file)
		}
	}
}
