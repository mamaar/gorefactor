package refactor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestMoveSymbol_AHiddenInternalPackageIsRefused(t *testing.T) {
	eng, dir := loadConfigsEngine(t, map[string]string{
		"a/a.go":            "package a\n\nfunc F() {}\n\nfunc G() { F() }\n",
		"b/internal/c/c.go": "package c\n",
	})

	_, err := eng.MoveSymbolAcrossConfigs(types.MoveSymbolRequest{
		SymbolName: "F", FromPackage: filepath.Join(dir, "a"), ToPackage: filepath.Join(dir, "b", "internal", "c"),
	})
	if err == nil || !strings.Contains(err.Error(), "internal") {
		t.Fatalf("err = %v", err)
	}
}
