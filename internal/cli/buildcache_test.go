package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func TestTemplateCacheCommands(t *testing.T) {
	h := newHarness(t)
	_, dir := buildSetup(t, h)
	h.mustRun(0, "template", "cache", "ls")
	if strings.Count(h.out(), "\n") != 1 {
		t.Errorf("an empty cache: %q", h.out())
	}
	h.mustRun(0, "template", "build", "app")
	name := builderName(t, h)
	h.mustRun(0, "template", "cache", "ls")
	if !strings.Contains(h.out(), name+"   "+projectCache(cacheDocker, dir)+"   "+officialtemplates.BuilderImage("")+"   gvisor    no ") {
		t.Errorf("ls: %q", h.out())
	}
	// An ordinary list does not have the builder.
	h.mustRun(0, "ls", "-q")
	if strings.Contains(h.out(), name) {
		t.Errorf("ls: %q", h.out())
	}
	h.mustRun(0, "ls", "-a")
	if !strings.Contains(h.out(), name) || !strings.Contains(h.out(), " builder ") {
		t.Errorf("ls -a: %q", h.out())
	}
	h.mustRun(0, "df")
	if !strings.Contains(h.out(), "build cache") || !strings.Contains(h.out(), "5.0 GiB") {
		t.Errorf("df: %q", h.out())
	}
	h.mustRun(0, "template", "cache", "prune")
	if h.out() != "Removed the build cache (5.0 GiB).\n" {
		t.Errorf("prune: %q", h.out())
	}
	h.mustRun(0, "df")
	if strings.Contains(h.out(), "build cache") {
		t.Errorf("df: %q", h.out())
	}
	h.mustRun(0, "template", "build", "app")
	h.mustRun(0, "reset", "-f")
	h.mustRun(0, "template", "cache", "ls", "-q")
	if h.out() != "" {
		t.Errorf("after a reset: %q", h.out())
	}
}

func TestHasPlatform(t *testing.T) {
	file := filepath.Join(t.TempDir(), "Dockerfile")
	for text, want := range map[string]bool{
		"FROM alpine\n": false,
		"FROM --platform=$BUILDPLATFORM golang AS b\nFROM alpine\n":  false,
		"FROM alpine\n  from  --platform=linux/arm64 alpine AS x\n":  true,
		"ARG P=linux/arm64\nFROM --platform=${P} alpine\n":           true,
		"# FROM --platform=linux/arm64 alpine\nFROM alpine\n":        false,
		"FROM --platform=\"${TARGETPLATFORM}\" alpine\nRUN echo x\n": false,
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := hasPlatform(file); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}
