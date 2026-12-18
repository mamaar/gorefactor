package errorwrap

import "testing"

func TestContextReadsAsWords(t *testing.T) {
	for _, tt := range []struct{ qualifier, name, want string }{
		{"p", "CreateOrder", "create order"},
		{"p", "parseOLSurface", "parse OL surface"},
		{"p", "ServeHTTP", "serve HTTP"},
		{"p", "HTTPServer", "HTTP server"},
		{"p", "parseIDs", "parse IDs"},
		{"p", "userIDsByName", "user IDs by name"},
		{"p", "getX", "get x"},
		{"p", "sumSHA256Of", "sum SHA256 of"},
		{"p", "load_order", "load order"},
		{"p", "LagreØkt", "lagre økt"},
		{"RoleScopedTxm", "scoped", "role scoped txm scoped"},
		{"App", "PDF", "app PDF"},
		{"mockoidc", "New", "mockoidc new"},
		{"seal", "Seal", "seal"},
		{"", "run", "run"},
	} {
		if got := contextText(tt.qualifier, tt.name); got != tt.want {
			t.Errorf("contextText(%q, %q) = %q, want %q", tt.qualifier, tt.name, got, tt.want)
		}
	}
}
