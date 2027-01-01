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
		{"[stage0] Building seeds for 00-bedrock", true, "seeds", "00-bedrock"},
		{"compiling gcc", false, "seeds", "00-bedrock"},
		{"Seeding 20-gnome ...", true, "seeds", "20-gnome"},
		{"Starting stage: releases", true, "releases", ""},
		{"Creating release matrixos/amd64/dev/22-kde", true, "releases", "22-kde"},
		{"Running images", true, "images", "22-kde"},
		{"All images built", true, "done", ""},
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
