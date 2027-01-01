package main

import "testing"

func TestParseBuildProgressLine(t *testing.T) {
	var p BuildProgress
	cases := []struct {
		line       string
		wantChange bool
		wantStage  string
		wantDetail string
	}{
		{"random log noise", false, "", ""},
		{"Seeding started at 2027-01-01", true, "seeds", ""},
		{"Seeding 00-bedrock ...", true, "seeds", "00-bedrock"},
		{"\x1b[32mSeeding 22-kde ...\x1b[0m", true, "seeds", "22-kde"},
		{"compiling gcc", false, "seeds", "22-kde"},
		{"Seeder built: 20-gnome", true, "seeds", "20-gnome"},
		{"Releasing 22-kde ...", true, "releases", "22-kde"},
		{"SUCCESS: All builds released.", true, "releases", ""},
		{"Images building started at 2027-01-01", true, "images", ""},
		{"Creating new images only for freshly built releases: 22-kde", true, "images", "22-kde"},
		{"Successfully built images for 1 releases:", true, "done", ""},
	}
	for _, tc := range cases {
		next, changed := ParseBuildProgressLine(p, tc.line)
		if changed != tc.wantChange || next.Stage != tc.wantStage || next.Detail != tc.wantDetail {
			t.Errorf("line %q: got (%+v, %v), want ({Stage:%q Detail:%q}, %v)",
				tc.line, next, changed, tc.wantStage, tc.wantDetail, tc.wantChange)
		}
		p = next
	}
}
