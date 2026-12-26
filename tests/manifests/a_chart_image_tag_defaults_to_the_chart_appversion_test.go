package manifests

// The chart's worker image defaults to v<appVersion> (cleat#3762).
//
// values.yaml carried `tag: latest`, so a `helm install` from a checkout deployed whatever "latest" meant when
// the cluster next pulled. The tag is now empty and `cleat.image` (templates/_helpers.tpl) defaults it to
// "v" + the chart's appVersion. The "v" is the published tag: release.yml pushes cleat-worker:vX.Y.Z and strips
// the "v" from the chart's appVersion, so the bare appVersion is a tag that does not exist.
//
// Three readings of the same property, none sufficient alone:
//   - the helper is executed here with the tag empty, absent and set (a text/template stand-in with a stub of sprig's
//     `default`, so it proves the helper's shape and that nothing else reads the tag, not sprig's semantics);
//   - a text-level predicate that every image reference in the chart goes through the helper, because a template
//     that went back to `.Values.image.tag` would render `repo:` with the tag empty and the first reading cannot see it;
//   - ci.yml's helm job runs the real helm over the whole chart, including the explicit-tag and release-pin cases.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
)

const imageHelper = "cleat.image"

// renderImage executes cleat.image with a Chart and the given image map. Unlike renderHelper it passes .Chart.
func renderImage(t *testing.T, src string, image map[string]any) string {
	t.Helper()
	tpl, err := template.New("root").
		// missingkey=zero is what helm uses: an absent key reads as the zero value, so `default` sees it.
		Option("missingkey=zero").
		Funcs(template.FuncMap{
			"default": func(d, v any) any {
				if v == nil || v == "" {
					return d
				}
				return v
			},
		}).
		Parse(helperDefine(t, src, imageHelper))
	if err != nil {
		t.Fatalf("parse %s: %v", imageHelper, err)
	}
	data := map[string]any{
		"Values": map[string]any{"image": image},
		// Version differs from AppVersion on purpose: a helper that read .Chart.Version would otherwise be indistinguishable.
		"Chart": map[string]any{"Version": "1.2.3", "AppVersion": "9.9.9-test"},
	}
	var out bytes.Buffer
	if err := tpl.ExecuteTemplate(&out, imageHelper, data); err != nil {
		t.Fatalf("execute %s: %v", imageHelper, err)
	}
	return out.String()
}

func TestChartImageDefaultsToVPlusAppVersion(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, helpersPath))
	if err != nil {
		t.Fatal(err)
	}
	const repo = "ghcr.io/example/worker"
	for _, c := range []struct {
		name  string
		image map[string]any
		want  string
	}{
		{"tag empty", map[string]any{"repository": repo, "tag": ""}, repo + ":v9.9.9-test"},
		{"tag absent", map[string]any{"repository": repo}, repo + ":v9.9.9-test"},
		{"tag set wins", map[string]any{"repository": repo, "tag": "v4.5.6"}, repo + ":v4.5.6"},
		{"tag latest restores the old default", map[string]any{"repository": repo, "tag": "latest"}, repo + ":latest"},
		{"a numeric tag is not mangled", map[string]any{"repository": repo, "tag": 12}, repo + ":12"},
	} {
		if got := renderImage(t, string(raw), c.image); got != c.want {
			t.Errorf("%s: cleat.image = %q, want %q", c.name, got, c.want)
		}
	}
}

// Every place the chart names the worker image goes through cleat.image, and nothing else reads image.tag.
func TestEveryChartImageReferenceGoesThroughTheHelper(t *testing.T) {
	dir := filepath.Join(repoRoot, "charts/cleat/templates")
	entries, err := os.ReadDir(dir) // non-recursive: no scratch worktree under the chart is read
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(b), ".Values.image.tag")
		if e.Name() == "_helpers.tpl" {
			if n != 1 {
				t.Errorf("_helpers.tpl reads .Values.image.tag %d times, want 1 (inside %s)", n, imageHelper)
			}
		} else if n != 0 {
			t.Errorf("%s reads .Values.image.tag directly (%d times); it must `include %q`, or an empty tag renders `repo:`", e.Name(), n, imageHelper)
		}
	}
	for _, f := range []string{"deployment.yaml", "migrate-job.yaml", "upgrade-guard.yaml"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), `include "`+imageHelper+`"`); n != 1 {
			t.Errorf("%s includes %s %d times, want exactly 1", f, imageHelper, n)
		}
	}
}

func TestChartValuesLeaveImageTagEmpty(t *testing.T) {
	image, ok := loadChartValues(t)["image"].(map[string]any)
	if !ok {
		t.Fatal("values.yaml declares no image map")
	}
	if tag, present := image["tag"]; !present || tag != "" {
		t.Fatalf("values.yaml image.tag = %#v, want \"\" (empty means v<appVersion>; release.yml's pin step anchors on it)", tag)
	}
}
