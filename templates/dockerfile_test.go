package officialtemplates

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseDockerfile(t *testing.T) {
	d, err := parseDockerfile(`# syntax=docker/dockerfile:1
# A comment with "quotes" and a \
ARG BASE_IMAGE=example.com/base:1
FROM ${BASE_IMAGE}

ARG TARGETARCH
ARG X_VERSION=1.2.3
ARG X_SUM=sha512-a+b/c==
USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN set -eux; \
    # A comment in a command.
    echo "USER nobody" ; \
    LABEL=x
COPY --chmod=0640 a.json /etc/x/b.json
LABEL io.x.name="x y" \
      io.x.command='["x","--y=z"]' \
      io.x.empty=""
USER agent
WORKDIR /home/agent/workspace
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &dockerfile{
		args:    map[string]string{"X_VERSION": "1.2.3", "X_SUM": "sha512-a+b/c=="},
		labels:  map[string]string{"io.x.name": "x y", "io.x.command": `["x","--y=z"]`, "io.x.empty": ""},
		files:   []copyFile{{source: "a.json", target: "/etc/x/b.json", mode: 0o640}},
		user:    "agent",
		workdir: "/home/agent/workspace",
		shell:   []string{"/bin/bash", "-o", "pipefail", "-c"},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("got  %+v\nwant %+v", d, want)
	}
}

// The arguments replace the default values, also in a label.
func TestParseDockerfileArgs(t *testing.T) {
	const df = "FROM ${BASE_IMAGE}\nARG A=1\nARG B=2\nLABEL x=\"${A}\" y=\"${B}\" z='${A}'\n"
	d, err := parseDockerfile(df, map[string]string{"A": "9"})
	if err != nil {
		t.Fatal(err)
	}
	if d.args["A"] != "9" || d.args["B"] != "2" || d.labels["x"] != "9" || d.labels["y"] != "2" || d.labels["z"] != "${A}" {
		t.Errorf("arguments %v, labels %v", d.args, d.labels)
	}
	for name, args := range map[string]map[string]string{
		"unknown":     {"C": "1"},
		"two words":   {"A": "1 2"},
		"a variable":  {"A": "$B"},
		"a line feed": {"A": "1\nUSER root"},
	} {
		if d, err := parseDockerfile(df, args); err == nil {
			t.Errorf("%s: %+v, no error", name, d)
		}
	}
}

// A form that the parser does not know is an error, so that no change of a
// Dockerfile gets lost in the template that the daemon makes.
func TestParseDockerfileErrors(t *testing.T) {
	for name, in := range map[string]string{
		"no FROM":               "",
		"another base":          "FROM debian:13",
		"two stages":            "FROM ${BASE_IMAGE}\nFROM ${BASE_IMAGE}",
		"before FROM":           "USER root\nFROM ${BASE_IMAGE}",
		"unknown instruction":   "ENV A=b",
		"ENTRYPOINT":            `ENTRYPOINT ["x"]`,
		"two arguments":         "ARG A=1\nARG A=2",
		"argument with a space": "ARG A=1 B=2",
		"argument variable":     "ARG A=${B}",
		"quoted argument":       `ARG A="1"`,
		"user variable":         "USER ${U}",
		"no user":               "USER",
		"relative folder":       "WORKDIR workspace",
		"shell string":          "SHELL /bin/sh",
		"shell word":            "SHELL [/bin/sh]",
		"label no value":        "LABEL a",
		"label no quotes":       "LABEL a=b",
		"label no end":          `LABEL a="b`,
		"label escape":          `LABEL a="b\"c"`,
		"label variable":        `LABEL a="${B}"`,
		"label two variables":   "ARG A=1\nLABEL a=\"${A}${A}\"",
		"label part variable":   "ARG A=1\nLABEL a=\"x${A}\"",
		"label plain variable":  "ARG A=1\nLABEL a=\"$A\"",
		"label text":            `LABEL a="b"c`,
		"two labels":            `LABEL a="b" a="c"`,
		"copy no mode":          "COPY a /etc/a",
		"copy bad mode":         "COPY --chmod=u+x a /etc/a",
		"copy setuid":           "COPY --chmod=4755 a /etc/a",
		"copy folder":           "COPY --chmod=0644 a/b /etc/a",
		"copy parent":           "COPY --chmod=0644 .. /etc/a",
		"copy relative":         "COPY --chmod=0644 a etc/a",
		"copy unclean":          "COPY --chmod=0644 a /etc/../a",
		"copy to a folder":      "COPY --chmod=0644 a /etc/",
		"copy two sources":      "COPY --chmod=0644 a b /etc/a",
		"copy from":             "COPY --from=x a /etc/a",
	} {
		if !strings.Contains(in, "FROM") && name != "no FROM" {
			in = "FROM ${BASE_IMAGE}\n" + in
		}
		if d, err := parseDockerfile(in, nil); err == nil {
			t.Errorf("%s: %+v, no error", name, d)
		}
	}
}
