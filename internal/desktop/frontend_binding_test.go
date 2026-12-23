package desktop

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
)

func TestFrontendBindingNamespaceAndMethods(t *testing.T) {
	appJS, err := os.ReadFile(filepath.Join("frontend", "app.js"))
	if err != nil {
		t.Fatalf("read frontend app.js: %v", err)
	}

	servicePattern := regexp.MustCompile(`const\s+service\s*=\s*"([^"]+)"`)
	serviceMatch := servicePattern.FindSubmatch(appJS)
	if len(serviceMatch) != 2 {
		t.Fatal("frontend Wails service namespace declaration not found")
	}
	const wantNamespace = "github.com/naheeju/klip-desktop/internal/desktop.Service."
	if got := string(serviceMatch[1]); got != wantNamespace {
		t.Fatalf("Wails service namespace = %q, want %q", got, wantNamespace)
	}

	callPattern := regexp.MustCompile(`api\("([A-Za-z][A-Za-z0-9_]*)"`)
	calls := callPattern.FindAllSubmatch(appJS, -1)
	if len(calls) == 0 {
		t.Fatal("no Wails service calls found in frontend app.js")
	}

	serviceType := reflect.TypeOf((*Service)(nil))
	seen := make(map[string]struct{}, len(calls))
	for _, call := range calls {
		method := string(call[1])
		if _, duplicate := seen[method]; duplicate {
			continue
		}
		seen[method] = struct{}{}
		if _, ok := serviceType.MethodByName(method); !ok {
			t.Errorf("frontend calls %q, but desktop.Service has no exported method with that name", method)
		}
	}
}
