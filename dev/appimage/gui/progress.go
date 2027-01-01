package main

import (
	"regexp"
	"strings"
)

// BuildProgress summarizes the current pipeline stage parsed from Stage 0 / vector log lines.
type BuildProgress struct {
	Stage  string `json:"stage"`            // "", "seeds", "releases", "images", "done"
	Detail string `json:"detail,omitempty"` // active flavor/ref or summary text
}

var (
	stagePhaseRe = regexp.MustCompile(`(?i)\b(?:running|starting|stage[: ])\s*(seeds?|releases?|images?)\b`)
	seederNameRe = regexp.MustCompile(`\b(\d{2}-[a-zA-Z0-9._-]+)\b`)
)

// ParseBuildProgressLine inspects a single log line and updates the current
// build progress snapshot if the line marks a stage or flavor transition.
func ParseBuildProgressLine(cur BuildProgress, line string) (BuildProgress, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return cur, false
	}
	next := cur

	switch {
	case strings.Contains(trimmed, "Starting stage: seeds"),
		strings.Contains(trimmed, "Building seeds"):
		next.Stage = "seeds"
		next.Detail = ""
	case strings.Contains(trimmed, "Starting stage: releases"),
		strings.Contains(trimmed, "Building releases"),
		strings.Contains(trimmed, "Creating release"):
		next.Stage = "releases"
		next.Detail = ""
	case strings.Contains(trimmed, "Starting stage: images"),
		strings.Contains(trimmed, "Building images"),
		strings.Contains(trimmed, "Creating image"):
		next.Stage = "images"
		next.Detail = ""
	case strings.Contains(trimmed, "pipeline completed"),
		strings.Contains(trimmed, "All images built"):
		next.Stage = "done"
		next.Detail = ""
	default:
		if m := stagePhaseRe.FindStringSubmatch(trimmed); m != nil {
			s := strings.ToLower(m[1])
			switch {
			case strings.HasPrefix(s, "seed"):
				next.Stage = "seeds"
			case strings.HasPrefix(s, "release"):
				next.Stage = "releases"
			case strings.HasPrefix(s, "image"):
				next.Stage = "images"
			}
		}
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
