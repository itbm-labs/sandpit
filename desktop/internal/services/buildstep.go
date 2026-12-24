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
