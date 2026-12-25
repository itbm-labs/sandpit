package services

import (
	"regexp"
	"strconv"
)

// maxBuildSteps is the most steps of a build that the app shows.
const maxBuildSteps = 1000

// buildStepLine is the plain progress line of BuildKit for a step of a
// Dockerfile, for example "#7 [stage-1  2/5] RUN make" or
// "#7 [linux/arm64 stage-1 2/5] RUN make". The names can be absent.
var buildStepLine = regexp.MustCompile(`^#\d{1,6} \[ *(?:[^\]\s]{1,128} +){0,3}(\d{1,4})/(\d{1,4})\](?: |$)`)

// parseBuildStep returns the number of the step and the number of the steps
// of a build output line. ok is false for each other line. The output comes
// from the builder sandbox, so the numbers are only for the progress bar.
func parseBuildStep(line string) (step, steps int, ok bool) {
	m := buildStepLine.FindStringSubmatch(line)
	if m == nil {
		return 0, 0, false
	}
	step, _ = strconv.Atoi(m[1])
	steps, _ = strconv.Atoi(m[2])
	if step < 1 || steps < step || steps > maxBuildSteps {
		return 0, 0, false
	}
	return step, steps, true
}

// buildLayerLine is the plain progress line of BuildKit for a layer of an
// image, for example "#7 sha256:0a1b... 10.49MB / 50.33MB 1.2s" or
// "#7 extracting sha256:0a1b... 3.1s".
var buildLayerLine = regexp.MustCompile(`^#\d{1,6} (extracting )?sha256:[0-9a-f]{64}(?: |$)`)

// buildDetail returns the progress text of a job for a build output line. A
// build reads and unpacks the layers of the base image for some minutes. The
// lines of BuildKit for this have only digests, so they become a text that a
// person can read. The output of the build keeps the lines.
func buildDetail(line string) string {
	m := buildLayerLine.FindStringSubmatch(line)
	switch {
	case m == nil:
		return cleanText(line, maxJobDetail)
	case m[1] != "":
		return "unpacking the layers of the base image"
	}
	return "reading the layers of the base image"
}
