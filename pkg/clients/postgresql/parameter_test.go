package postgresql

import "testing"

func TestParameterValueLiteral(t *testing.T) {
	cases := map[string]struct {
		name  string
		value string
		want  string
	}{
		"List":                      {name: "search_path", value: "s1, s2", want: `'s1','s2'`},
		"ListQuotedElements":        {name: "search_path", value: `"$user", 'MySchema',public`, want: `'$user','MySchema','public'`},
		"ListCommaInElement":        {name: "search_path", value: `"a,b", c`, want: `'a,b','c'`},
		"ListEscapedQuote":          {name: "search_path", value: `"a""b"`, want: `'a"b'`},
		"ListQuoteInsideElement":    {name: "search_path", value: "it's, public", want: `'it''s','public'`},
		"ListEscapedQuoteAndComma":  {name: "search_path", value: `"a""b,c", d`, want: `'a"b,c','d'`},
		"ListUnterminatedQuote":     {name: "search_path", value: `"a, b`, want: `'"a, b'`},
		"ListOutputPlugins":         {name: "output_plugin_libraries", value: "pgoutput, test_decoding", want: `'pgoutput','test_decoding'`},
		"ListEmpty":                 {name: "search_path", value: "", want: `''`},
		"ListNameIgnoresCase":       {name: "Search_Path", value: "s1,s2", want: `'s1','s2'`},
		"NotAListKeepsComma":        {name: "application_name", value: "a, b", want: `'a, b'`},
		"NotAListQuoted":            {name: "work_mem", value: "'64MB'", want: `'64MB'`},
		"NotAListQuoteInside":       {name: "application_name", value: `my "app"`, want: `'my "app"'`},
		"NotAListSingleQuoteInside": {name: "application_name", value: "it's", want: `'it''s'`},
		"NotAListQuotedItems":       {name: "DateStyle", value: `"ISO", "DMY"`, want: `'"ISO", "DMY"'`},
		"NotAListSurroundingSpace":  {name: "enable_seqscan", value: " off\n", want: `'off'`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ParameterValueLiteral(tc.name, tc.value); got != tc.want {
				t.Errorf("ParameterValueLiteral(%q, %q): want %s, got %s", tc.name, tc.value, tc.want, got)
			}
		})
	}
}

func TestParameterUpToDate(t *testing.T) {
	cases := map[string]struct {
		name     string
		observed string
		desired  string
		want     bool
	}{
		"ListQuoting":           {name: "search_path", observed: `"MySchema"`, desired: "MySchema", want: true},
		"ListSpaces":            {name: "search_path", observed: `"$user", public`, desired: `"$user",public`, want: true},
		"ListOneElement":        {name: "search_path", observed: `"s1, s2"`, desired: "s1, s2", want: false},
		"ListOrder":             {name: "search_path", observed: "s1, s2", desired: "s2, s1", want: false},
		"ListCase":              {name: "search_path", observed: "myschema", desired: "MySchema", want: false},
		"NotAList":              {name: "application_name", observed: "a, b", desired: "a, b", want: true},
		"NotAListSpaces":        {name: "application_name", observed: "a, b", desired: "a,b", want: false},
		"NotAListQuoting":       {name: "work_mem", observed: "64MB", desired: "'64MB'", want: true},
		"NotAListKeptQuotes":    {name: "application_name", observed: `"a"`, desired: `"a"`, want: true},
		"NotAListRemovedQuotes": {name: "application_name", observed: `"a"`, desired: "a", want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ParameterUpToDate(tc.name, tc.observed, tc.desired); got != tc.want {
				t.Errorf("ParameterUpToDate(%q, %q, %q): want %t, got %t", tc.name, tc.observed, tc.desired, tc.want, got)
			}
		})
	}
}
