package main

import (
	"regexp"
	"strings"

	"matrixos/vector/lib/worker"
)

// BuildProgress summarizes the current pipeline stage parsed from Stage 0 / vector log lines.
type BuildProgress struct {
	Stage  string `json:"stage"`            // "", "seeds", "releases", "images", "done"
	Detail string `json:"detail,omitempty"` // active flavor/ref or summary text
}

var seederNameRe = regexp.MustCompile(`\b(\d{2}-[a-zA-Z][a-zA-Z0-9._-]*)\b`)

// ParseBuildProgressLine inspects a single log line emitted by vector/Stage 0
// and updates the current build progress snapshot on stage/flavor transitions.
func ParseBuildProgressLine(cur BuildProgress, line string) (BuildProgress, bool) {
	trimmed := strings.TrimSpace(worker.StripANSI(line))
	if trimmed == "" {
		return cur, false
	}
	next := cur

	switch {
	case strings.Contains(trimmed, "Seeding started at"),
		strings.HasPrefix(trimmed, "Seeding "),
		strings.Contains(trimmed, "Seeder built:"),
		strings.Contains(trimmed, "Building seeds"):
		next.Stage = "seeds"
		if strings.Contains(trimmed, "Seeding started at") {
			next.Detail = ""
		}
	case strings.HasPrefix(trimmed, "Releasing "),
		strings.Contains(trimmed, "Built release:"),
		strings.Contains(trimmed, "SUCCESS: All builds released"),
		strings.Contains(trimmed, "Building releases"):
		next.Stage = "releases"
		if strings.Contains(trimmed, "SUCCESS: All builds released") {
			next.Detail = ""
		}
	case strings.Contains(trimmed, "Creating new images only for freshly built releases"),
		strings.Contains(trimmed, "Creating only images"),
		strings.Contains(trimmed, "Forcing new images"),
		strings.Contains(trimmed, "Images building started at"),
		strings.Contains(trimmed, "Building images"):
		next.Stage = "images"
		if strings.Contains(trimmed, "Images building started at") {
			next.Detail = ""
		}
	case strings.Contains(trimmed, "Successfully built images for"),
		strings.Contains(trimmed, "pipeline completed"):
		next.Stage = "done"
		next.Detail = ""
	}

	if next.Stage != "" && next.Stage != "done" {
		if m := seederNameRe.FindStringSubmatch(trimmed); m != nil {
			next.Detail = m[1]
		}
	}

	if next == cur {
		return cur, false
	}
	return next, true
}
