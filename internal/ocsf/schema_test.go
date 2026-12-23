package ocsf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// This file checks records against the vendored OCSF schema in
// testdata/ocsf-1.10.0: the class and object files of schema.ocsf.io with
// the profiles host and security_control, and the data types.

type schemaAttr struct {
	Type        string                              `json:"type"`
	ObjectType  string                              `json:"object_type"`
	IsArray     bool                                `json:"is_array"`
	Requirement string                              `json:"requirement"`
	Sibling     string                              `json:"sibling"`
	Profiles    []string                            `json:"profiles"`
	Enum        map[string]struct{ Caption string } `json:"enum"`
	Deprecated  json.RawMessage                     `json:"@deprecated"`
}

type schemaDef struct {
	Name         string                `json:"name"`
	Caption      string                `json:"caption"`
	UID          int                   `json:"uid"`
	CategoryUID  int                   `json:"category_uid"`
	CategoryName string                `json:"category_name"`
	Profiles     []string              `json:"profiles"`
	Attributes   map[string]schemaAttr `json:"attributes"`
	Constraints  struct {
		AtLeastOne []string `json:"at_least_one"`
		JustOne    []string `json:"just_one"`
	} `json:"constraints"`
}

type schemaDataType struct {
	Type   string    `json:"type"`
	Regex  string    `json:"regex"`
	Range  []float64 `json:"range"`
	MaxLen int       `json:"max_len"`
	re     *regexp.Regexp
}

type schema struct {
	classes map[int]*schemaDef
	objects map[string]*schemaDef
	types   map[string]*schemaDataType
}

var (
	schemaOnce sync.Once
	loaded     *schema
	loadErr    error
)

// loadSchema reads the vendored schema once.
func loadSchema(t testing.TB) *schema {
	t.Helper()
	schemaOnce.Do(func() { loaded, loadErr = readSchema() })
	if loadErr != nil {
		t.Fatalf("read the vendored schema: %v", loadErr)
	}
	return loaded
}

func readSchema() (*schema, error) {
	s := &schema{classes: map[int]*schemaDef{}, objects: map[string]*schemaDef{}, types: map[string]*schemaDataType{}}
	read := func(path string, v any) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, v)
	}
	for _, c := range schemaClasses {
		var d schemaDef
		if err := read(filepath.Join(schemaDir, "classes", c+".json"), &d); err != nil {
			return nil, err
		}
		s.classes[d.UID] = &d
	}
	for _, o := range schemaObjects {
		var d schemaDef
		if err := read(filepath.Join(schemaDir, "objects", o+".json"), &d); err != nil {
			return nil, err
		}
		s.objects[d.Name] = &d
	}
	if err := read(filepath.Join(schemaDir, "data_types.json"), &s.types); err != nil {
		return nil, err
	}
	for name, dt := range s.types {
		if dt.Regex != "" {
			re, err := regexp.Compile(dt.Regex)
			if err != nil {
				return nil, fmt.Errorf("data type %s: %w", name, err)
			}
			dt.re = re
		}
	}
	return s, nil
}

// validator collects the errors of one record.
type validator struct {
	s        *schema
	profiles []string
	errs     []string
}

func (v *validator) errorf(path, format string, args ...any) {
	v.errs = append(v.errs, path+": "+fmt.Sprintf(format, args...))
}

// validateRecord checks the JSON form of a record. It returns the errors.
func validateRecord(t testing.TB, b []byte) []string {
	s := loadSchema(t)
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var rec map[string]any
	if err := d.Decode(&rec); err != nil {
		return []string{"not a JSON object: " + err.Error()}
	}
	v := &validator{s: s}
	uid, ok := intValue(rec["class_uid"])
	if !ok {
		return []string{"class_uid: missing or not an integer"}
	}
	c, ok := s.classes[int(uid)]
	if !ok {
		return []string{fmt.Sprintf("class_uid: class %d is not in the vendored schema", uid)}
	}
	if md, ok := rec["metadata"].(map[string]any); ok {
		if ver, _ := md["version"].(string); ver != Version {
			v.errorf("metadata.version", "got %q, want %q", ver, Version)
		}
		if ps, ok := md["profiles"].([]any); ok {
			for _, p := range ps {
				name, _ := p.(string)
				if !slices.Contains(c.Profiles, name) {
					v.errorf("metadata.profiles", "the class has no profile %q", name)
				}
				v.profiles = append(v.profiles, name)
			}
		}
	}
	v.object("", c, rec)
	v.classRules(c, rec)
	return v.errs
}

// classRules checks the rules of the classification attributes.
func (v *validator) classRules(c *schemaDef, rec map[string]any) {
	if cat, _ := intValue(rec["category_uid"]); int(cat) != c.CategoryUID {
		v.errorf("category_uid", "got %d, want %d", cat, c.CategoryUID)
	}
	if name, _ := rec["class_name"].(string); name != c.Caption {
		v.errorf("class_name", "got %q, want %q", name, c.Caption)
	}
	activity, _ := intValue(rec["activity_id"])
	typeUID, _ := intValue(rec["type_uid"])
	if want := int64(c.UID)*100 + activity; typeUID != want {
		v.errorf("type_uid", "got %d, want %d", typeUID, want)
	}
	activityName, _ := rec["activity_name"].(string)
	if typeName, _ := rec["type_name"].(string); typeName != c.Caption+": "+activityName {
		v.errorf("type_name", "got %q, want %q", typeName, c.Caption+": "+activityName)
	}
	if t, ok := intValue(rec["time"]); !ok || t < 0 {
		v.errorf("time", "not a time")
	}
}

// object checks an object against its definition.
func (v *validator) object(path string, def *schemaDef, obj map[string]any) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		at := join(path, k)
		a, ok := def.Attributes[k]
		if !ok {
			v.errorf(at, "%s has no attribute %q", def.Name, k)
			continue
		}
		if len(a.Deprecated) > 0 && string(a.Deprecated) != "null" {
			v.errorf(at, "the attribute is deprecated")
		}
		if len(a.Profiles) > 0 && !slices.ContainsFunc(a.Profiles, func(p string) bool { return slices.Contains(v.profiles, p) }) {
			v.errorf(at, "the attribute needs one of the profiles %v in metadata.profiles", a.Profiles)
		}
		v.value(at, a, obj[k])
		if a.Sibling != "" && len(a.Enum) > 0 {
			v.sibling(path, a, obj[k], obj[a.Sibling])
		}
	}
	for name, a := range def.Attributes {
		if a.Requirement == "required" {
			if _, ok := obj[name]; !ok {
				v.errorf(join(path, name), "a required attribute of %s is missing", def.Name)
			}
		}
	}
	if l := def.Constraints.AtLeastOne; len(l) > 0 && !slices.ContainsFunc(l, func(n string) bool { _, ok := obj[n]; return ok }) {
		v.errorf(path, "%s needs at least one of %v", def.Name, l)
	}
	if l := def.Constraints.JustOne; len(l) > 0 {
		n := 0
		for _, name := range l {
			if _, ok := obj[name]; ok {
				n++
			}
		}
		if n != 1 {
			v.errorf(path, "%s needs just one of %v", def.Name, l)
		}
	}
}

// sibling checks that the caption attribute of an enum attribute has the
// caption of the value. The value 99 (Other) takes any caption that is not
// empty.
func (v *validator) sibling(path string, a schemaAttr, value, caption any) {
	if caption == nil {
		return
	}
	s, ok := caption.(string)
	if !ok {
		v.errorf(join(path, a.Sibling), "not a string")
		return
	}
	key := fmt.Sprint(value)
	if key == "99" {
		if s == "" {
			v.errorf(join(path, a.Sibling), "empty caption for the value Other")
		}
		return
	}
	if e, ok := a.Enum[key]; ok && e.Caption != s {
		// type_name of Other activities has the label of the activity.
		if len(key) <= 2 || !strings.HasSuffix(key, "99") || !strings.HasPrefix(s, strings.SplitN(e.Caption, ":", 2)[0]+": ") {
			v.errorf(join(path, a.Sibling), "got %q, want %q", s, e.Caption)
		}
	}
}

// value checks one attribute value.
func (v *validator) value(path string, a schemaAttr, val any) {
	if a.IsArray {
		l, ok := val.([]any)
		if !ok {
			v.errorf(path, "not an array")
			return
		}
		for i, e := range l {
			v.single(fmt.Sprintf("%s[%d]", path, i), a, e)
		}
		return
	}
	v.single(path, a, val)
}

func (v *validator) single(path string, a schemaAttr, val any) {
	if a.Type == "object_t" {
		obj, ok := val.(map[string]any)
		if !ok {
			v.errorf(path, "not an object")
			return
		}
		if a.ObjectType == "object" {
			return // Any object.
		}
		def, ok := v.s.objects[a.ObjectType]
		if !ok {
			v.errorf(path, "the object %s is not in the vendored schema: add it to schemaObjects", a.ObjectType)
			return
		}
		v.object(path, def, obj)
		return
	}
	v.scalar(path, a.Type, val)
	if len(a.Enum) > 0 {
		if _, ok := a.Enum[fmt.Sprint(val)]; !ok {
			v.errorf(path, "the value %v is not in the enum", val)
		}
	}
}

// scalar checks a value against a data type and its base types.
func (v *validator) scalar(path, typ string, val any) {
	switch typ {
	case "string_t":
		if _, ok := val.(string); !ok {
			v.errorf(path, "not a string")
		}
		return
	case "integer_t", "long_t":
		if _, ok := intValue(val); !ok {
			v.errorf(path, "not an integer")
		}
		return
	case "float_t":
		if _, ok := val.(json.Number); !ok {
			v.errorf(path, "not a number")
		}
		return
	case "boolean_t":
		if _, ok := val.(bool); !ok {
			v.errorf(path, "not a boolean")
		}
		return
	case "json_t":
		return
	}
	dt, ok := v.s.types[typ]
	if !ok || dt.Type == "" {
		v.errorf(path, "unknown data type %s", typ)
		return
	}
	v.scalar(path, dt.Type, val)
	if s, ok := val.(string); ok {
		if dt.MaxLen > 0 && len(s) > dt.MaxLen {
			v.errorf(path, "longer than %d", dt.MaxLen)
		}
		if dt.re != nil && !dt.re.MatchString(s) {
			v.errorf(path, "%q does not match the %s pattern", s, typ)
		}
	}
	if n, ok := val.(json.Number); ok && len(dt.Range) == 2 {
		f, err := n.Float64()
		if err != nil || f < dt.Range[0] || f > dt.Range[1] {
			v.errorf(path, "%v is out of the range %v", n, dt.Range)
		}
	}
}

func intValue(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return 0, false
	}
	return i, true
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// TestOCSFSchema checks each golden record against the vendored schema,
// and checks that the validator finds errors in records that break it.
func TestOCSFSchema(t *testing.T) {
	loadSchema(t)
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no golden records")
	}
	classesSeen := map[int]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range validateRecord(t, b) {
			t.Errorf("%s: %s", filepath.Base(f), e)
		}
		var r struct {
			ClassUID int `json:"class_uid"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		classesSeen[r.ClassUID] = true
	}
	for uid := range loadSchema(t).classes {
		if !classesSeen[uid] {
			t.Errorf("no golden record of class %d", uid)
		}
	}
	for uid := range classes {
		if _, ok := loadSchema(t).classes[uid]; !ok {
			t.Errorf("class %d is not in the vendored schema", uid)
		}
	}
}

// TestValidatorFindsErrors checks that the validator refuses records
// that break the schema, so that a passing golden means something.
func TestValidatorFindsErrors(t *testing.T) {
	good := `{"class_uid":4001,"class_name":"Network Activity","category_uid":4,"category_name":"Network Activity",` +
		`"activity_id":6,"activity_name":"Traffic","type_uid":400106,"type_name":"Network Activity: Traffic","time":1,` +
		`"severity_id":1,"severity":"Informational","metadata":{"version":"1.10.0","product":{"name":"Sandpit"}},` +
		`"src_endpoint":{"name":"sb"}}`
	if errs := validateRecord(t, []byte(good)); len(errs) > 0 {
		t.Fatalf("good record: %v", errs)
	}
	edit := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("no %q in the good record", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	tests := map[string]string{
		"unknown key":        edit(`"time":1`, `"time":1,"bogus":1`),
		"missing required":   edit(`"severity_id":1,`, ``),
		"bad enum":           edit(`"severity_id":1`, `"severity_id":7`),
		"bad caption":        edit(`"severity":"Informational"`, `"severity":"Low"`),
		"bad type_uid":       edit(`400106`, `400105`),
		"bad type_name":      edit(`"Network Activity: Traffic"`, `"Network Activity: Refuse"`),
		"bad class name":     edit(`"class_name":"Network Activity"`, `"class_name":"HTTP Activity"`),
		"bad ip":             edit(`{"name":"sb"}`, `{"name":"sb","ip":"300.1.1.1"}`),
		"bad port":           edit(`{"name":"sb"}`, `{"name":"sb","port":70000}`),
		"string for int":     edit(`"time":1`, `"time":"1"`),
		"no endpoint":        edit(`,"src_endpoint":{"name":"sb"}`, ``),
		"empty endpoint":     edit(`{"name":"sb"}`, `{"port":1}`),
		"deprecated":         edit(`"time":1`, `"time":1,"proxy":{"name":"p"}`),
		"no profile":         edit(`"time":1`, `"time":1,"action_id":1`),
		"unvendored object":  edit(`"time":1`, `"time":1,"tls":{}`),
		"wrong version":      edit(`"1.10.0"`, `"1.9.0"`),
		"bad nested enum":    edit(`{"name":"sb"}`, `{"name":"sb","type_id":42}`),
		"bad other caption":  edit(`"activity_id":6,"activity_name":"Traffic"`, `"activity_id":99,"activity_name":""`),
		"unknown class":      edit(`"class_uid":4001`, `"class_uid":1001`),
		"second unknown key": edit(`"time":1`, `"time":1,"metadata2":1`),
		"object for string":  edit(`"activity_name":"Traffic"`, `"activity_name":{}`),
		"missing product":    edit(`,"product":{"name":"Sandpit"}`, ``),
		"bad metadata field": edit(`"version":"1.10.0"`, `"version":"1.10.0","sequence":1.5`),
	}
	for name, rec := range tests {
		if errs := validateRecord(t, []byte(rec)); len(errs) == 0 {
			t.Errorf("%s: the validator found no error", name)
		}
	}
}
