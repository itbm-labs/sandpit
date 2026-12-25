package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type duration = time.Duration

// scenario is the file that says what the demo shows. See scenario.yaml.
type scenario struct {
	Title   string            `yaml:"title"`
	Columns int               `yaml:"columns"`
	Rows    int               `yaml:"rows"`
	Key     duration          `yaml:"key"`
	Line    duration          `yaml:"line"`
	Wait    duration          `yaml:"wait"`
	Pause   duration          `yaml:"pause"`
	Hold    duration          `yaml:"hold"`
	Folder  string            `yaml:"folder"`
	Files   map[string]string `yaml:"files"`
	// LeaveOut is the start of the lines that the demo does not show.
	LeaveOut string   `yaml:"leave_out"`
	Prepare  []string `yaml:"prepare"`
	Steps    []step   `yaml:"steps"`
}

// step is one command of the scenario.
type step struct {
	// Say is a comment that the picture shows above the command.
	Say string `yaml:"say"`
	// Run is the command. A shell runs it in the project folder.
	Run string `yaml:"run"`
	// When the output ends with After, the recorder types Type and Enter.
	After string `yaml:"after"`
	Type  string `yaml:"type"`
	// Exit is the exit code that the command must have.
	Exit int `yaml:"exit"`
	// Expect is a text that the output must have. So a demo that went wrong
	// writes no pictures.
	Expect string `yaml:"expect"`
	// Pause is the time after the output. Zero is the pause of the scenario.
	Pause duration `yaml:"pause"`
}

// load reads and checks a scenario.
func load(file string) (*scenario, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var sc scenario
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&sc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := sc.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return &sc, nil
}

func (sc *scenario) check() error {
	switch {
	case sc.Columns < 40 || sc.Columns > 200 || sc.Rows < 5 || sc.Rows > 60:
		return errors.New("the terminal must have 40 to 200 columns and 5 to 60 rows")
	case sc.Key <= 0 || sc.Line <= 0 || sc.Wait <= 0 || sc.Pause <= 0 || sc.Hold <= 0:
		return errors.New("each of key, line, wait, pause and hold must be more than zero")
	case !path.IsAbs(sc.Folder) || sc.Folder != path.Clean(sc.Folder):
		return errors.New("folder must be an absolute path")
	case sc.Title == "" || len(sc.Steps) == 0:
		return errors.New("the scenario needs a title and steps")
	}
	for name := range sc.Files {
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the file %q is not in the folder", name)
		}
	}
	for i, s := range sc.Steps {
		switch {
		case s.Run == "" || strings.Contains(s.Run+s.Say+s.Type, "\n"):
			return fmt.Errorf("step %d: run must have one line, and say and type at most one", i+1)
		case (s.After == "") != (s.Type == ""):
			return fmt.Errorf("step %d: after and type go together", i+1)
		}
	}
	return nil
}
