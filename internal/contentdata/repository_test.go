package contentdata

import (
	"reflect"
	"strings"
	"testing"

	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

func TestValidateIdent(t *testing.T) {
	valid := []string{
		"my_table",
		"Dataset123",
		"project-id",
		"name with spaces",
		"日本語テーブル",
		"",
	}
	for _, id := range valid {
		if err := validateIdent("table", id); err != nil {
			t.Errorf("validateIdent(%q) returned error, want nil: %v", id, err)
		}
	}

	invalid := []string{
		"tbl`",
		"`; DROP TABLE x; --",
		"tbl\\",
		"a\\`; DROP TABLE victim; --",
	}
	for _, id := range invalid {
		if err := validateIdent("table", id); err == nil {
			t.Errorf("validateIdent(%q) returned nil, want error", id)
		}
	}
}

func TestTablePathRejectsInjection(t *testing.T) {
	r := NewRepository()

	got, err := r.tablePath("proj", "ds", "tbl")
	if err != nil {
		t.Fatalf("tablePath returned unexpected error: %v", err)
	}
	if want := "proj.ds.tbl"; got != want {
		t.Errorf("tablePath = %q, want %q", got, want)
	}

	// The payload below escaped the backtick-quoted identifier and dropped a
	// table when escaping alone was relied upon; it must now be rejected
	// before any SQL is built.
	cases := []struct{ project, dataset, table string }{
		{"a`; DROP TABLE victim; --", "ds", "tbl"},
		{"proj", "d`s", "tbl"},
		{"proj", "ds", "a\\`; DROP TABLE victim; --"},
	}
	for _, c := range cases {
		if _, err := r.tablePath(c.project, c.dataset, c.table); err == nil {
			t.Errorf("tablePath(%q, %q, %q) returned nil, want error", c.project, c.dataset, c.table)
		}
	}
}

func TestRoutinePathRejectsInjection(t *testing.T) {
	r := NewRepository()

	got, err := r.routinePath("proj", "ds", "fn")
	if err != nil {
		t.Fatalf("routinePath returned unexpected error: %v", err)
	}
	if want := "proj.ds.fn"; got != want {
		t.Errorf("routinePath = %q, want %q", got, want)
	}

	if _, err := r.routinePath("proj", "ds", "fn`; DROP TABLE victim; --"); err == nil {
		t.Error("routinePath with a backtick in the routine ID returned nil, want error")
	}
}

func TestEscapeIdent(t *testing.T) {
	if got, want := escapeIdent("plain"), "plain"; got != want {
		t.Errorf("escapeIdent(plain) = %q, want %q", got, want)
	}
	if got := escapeIdent("a`b"); !strings.Contains(got, "``") {
		t.Errorf("escapeIdent(a`b) = %q, want a doubled backtick", got)
	}
}

func TestQueryParameterValueToGoValue_TypedLeaves(t *testing.T) {
	r := NewRepository()
	scalar := func(typ string) *bigqueryv2.QueryParameterType {
		return &bigqueryv2.QueryParameterType{Type: typ}
	}
	array := func(typ string, values ...string) (*bigqueryv2.QueryParameterType, *bigqueryv2.QueryParameterValue) {
		elems := make([]*bigqueryv2.QueryParameterValue, 0, len(values))
		for _, v := range values {
			elems = append(elems, &bigqueryv2.QueryParameterValue{Value: v})
		}
		return &bigqueryv2.QueryParameterType{Type: "ARRAY", ArrayType: scalar(typ)},
			&bigqueryv2.QueryParameterValue{ArrayValues: elems}
	}

	for _, tc := range []struct {
		name   string
		typ    string
		values []string
		want   []interface{}
	}{
		{"int64 elements", "INT64", []string{"1", "2"}, []interface{}{int64(1), int64(2)}},
		{"bool elements", "BOOL", []string{"true", "false"}, []interface{}{true, false}},
		{"float64 elements", "FLOAT64", []string{"1.5"}, []interface{}{1.5}},
		{"string elements", "STRING", []string{"1", "true"}, []interface{}{"1", "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ptype, value := array(tc.typ, tc.values...)
			got, err := r.queryParameterValueToGoValue(ptype, value)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	t.Run("struct fields", func(t *testing.T) {
		ptype := &bigqueryv2.QueryParameterType{
			Type: "STRUCT",
			StructTypes: []*bigqueryv2.QueryParameterTypeStructTypes{
				{Name: "n", Type: scalar("INT64")},
				{Name: "s", Type: scalar("STRING")},
			},
		}
		value := &bigqueryv2.QueryParameterValue{
			StructValues: map[string]bigqueryv2.QueryParameterValue{
				"n": {Value: "7"},
				"s": {Value: "7"},
			},
		}
		got, err := r.queryParameterValueToGoValue(ptype, value)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]interface{}{"n": int64(7), "s": "7"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %#v, want %#v", got, want)
		}
	})

	t.Run("scalar parameter", func(t *testing.T) {
		got, err := r.queryParameterValueToGoValue(scalar("INT64"), &bigqueryv2.QueryParameterValue{Value: "42"})
		if err != nil {
			t.Fatal(err)
		}
		if got != int64(42) {
			t.Errorf("got %#v, want int64(42)", got)
		}
	})
}

func TestEncodeSchemaField_QuotesNestedFieldNames(t *testing.T) {
	r := NewRepository()
	field := &bigqueryv2.TableFieldSchema{
		Name: "groups",
		Type: "RECORD",
		Mode: "REPEATED",
		Fields: []*bigqueryv2.TableFieldSchema{
			{Name: "hash", Type: "STRING"},
			{
				Name: "limits",
				Type: "RECORD",
				Fields: []*bigqueryv2.TableFieldSchema{
					{Name: "order", Type: "INTEGER"},
				},
			},
		},
	}
	want := "ARRAY<STRUCT<`hash` STRING,`limits` STRUCT<`order` INT64>>>"
	if got := r.encodeSchemaField(field); got != want {
		t.Errorf("encodeSchemaField = %q, want %q", got, want)
	}
}

func TestValidateFieldNames(t *testing.T) {
	nested := func(name string) []*bigqueryv2.TableFieldSchema {
		return []*bigqueryv2.TableFieldSchema{{
			Name: "outer",
			Type: "RECORD",
			Fields: []*bigqueryv2.TableFieldSchema{{
				Name:   "inner",
				Type:   "RECORD",
				Fields: []*bigqueryv2.TableFieldSchema{{Name: name, Type: "STRING"}},
			}},
		}}
	}
	if err := validateFieldNames(nested("hash")); err != nil {
		t.Errorf("validateFieldNames(hash) returned error, want nil: %v", err)
	}
	if err := validateFieldNames(nested("x` STRING>>); DROP TABLE t; --")); err == nil {
		t.Error("validateFieldNames accepted a nested field name holding a backtick")
	}
}
