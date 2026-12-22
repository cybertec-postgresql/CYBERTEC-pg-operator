package users

import "testing"

func TestQuoteParameterValue(t *testing.T) {
	for _, tt := range []struct{ name, value, want string }{
		{"log_statement", "", "''"},
		{"search_path", "", "''"},
		{"log_statement", "a", "'a'"},
		{"log_statement", "all", "'all'"},
		{"log_statement", "'all'", "'all'"},
		{"search_path", `'"$user", public'`, `"$user", public`},
		{"search_path", `'`, `'''`},
	} {
		if got := quoteParameterValue(tt.name, tt.value); got != tt.want {
			t.Errorf("%s = %q: got %s, want %s", tt.name, tt.value, got, tt.want)
		}
	}
}
