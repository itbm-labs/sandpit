package ocsf

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// updateSchema downloads the schema files of schemaClasses and
// schemaObjects from schema.ocsf.io into testdata. Run:
//
//	go test ./internal/ocsf -run TestOCSFSchemaDrift -update-schema
var updateSchema = flag.Bool("update-schema", false, "download the OCSF schema files into testdata")

// schemaBase is the API of the schema of Version. The profiles parameter
// adds the attributes of the profiles that the records use.
const (
	schemaBase     = "https://schema.ocsf.io/" + Version + "/api/"
	schemaProfiles = "?profiles=" + ProfileHost + "," + ProfileSecurityControl
)

// schemaDir is the folder of the vendored schema.
var schemaDir = filepath.Join("testdata", "ocsf-"+Version)

// schemaClasses are the classes of the records: the vendored schema holds
// exactly these classes.
var schemaClasses = []string{
	"base_event", "detection_finding", "authentication", "entity_management",
	"network_activity", "http_activity", "dns_activity", "application_lifecycle",
}

// schemaObjects are the objects that the records use.
var schemaObjects = []string{
	"metadata", "product", "device", "actor", "user", "service",
	"network_endpoint", "network_connection_info", "network_traffic",
	"firewall_rule", "policy", "http_request", "http_response", "url",
	"dns_query", "dns_answer", "finding_info", "evidences",
	"managed_entity", "application", "object",
}

// schemaFiles returns the vendored files and the URLs of their source.
func schemaFiles() map[string]string {
	files := map[string]string{"data_types.json": schemaBase + "data_types"}
	for _, c := range schemaClasses {
		files[filepath.Join("classes", c+".json")] = schemaBase + "classes/" + c + schemaProfiles
	}
	for _, o := range schemaObjects {
		files[filepath.Join("objects", o+".json")] = schemaBase + "objects/" + o + schemaProfiles
	}
	return files
}

// TestOCSFSchemaDrift compares the vendored schema with schema.ocsf.io.
// It needs the network, so it runs only with SANDPIT_OCSF_DRIFT=1 (the
// weekly drift job) or -update-schema.
func TestOCSFSchemaDrift(t *testing.T) {
	if os.Getenv("SANDPIT_OCSF_DRIFT") != "1" && !*updateSchema {
		t.Skip("set SANDPIT_OCSF_DRIFT=1 to compare the vendored OCSF schema with schema.ocsf.io")
	}
	client := &http.Client{Timeout: time.Minute}
	for name, url := range schemaFiles() {
		got, err := fetchSchema(client, url)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		path := filepath.Join(schemaDir, name)
		if *updateSchema {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: schema.ocsf.io changed the file. Run the test with -update-schema, check the diff and the records, then commit the file.", name)
		}
	}
}

// fetchSchema downloads a schema file and returns its canonical form:
// indented JSON with sorted keys.
func fetchSchema(c *http.Client, url string) ([]byte, error) {
	resp, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	return canonicalJSON(body)
}

func canonicalJSON(b []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
