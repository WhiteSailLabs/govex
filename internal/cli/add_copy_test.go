package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/govex-go/govex/internal/modfile"
)

func TestRunAddCopyLocalSingleFileAndModAlignment(t *testing.T) {
	// Source component lives in an external directory with `mod feedback`.
	extDir := t.TempDir()
	toastSrc := `// Custom Toast component
mod feedback

export component Toast(msg string = "Saved") {
    return <div role="status">{msg}</div>
}
`
	srcFile := filepath.Join(extDir, "Toast.gox")
	if err := os.WriteFile(srcFile, []byte(toastSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Destination project uses `_mods.gox` with existing `ui -> "./core/ui/"`.
	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, "core", "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/demo\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "_mods.gox"), []byte("map {\n    root -> \"./core/App.gox\"\n    ui -> \"./core/ui/\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appSrc := `mod app

from "ui" use { Toast }

export component App() {
    return <main><Toast msg="Hello" /></main>
}
`
	if err := os.WriteFile(filepath.Join(projDir, "core", "App.gox"), []byte(appSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Copy single file into `--out core/ui` via `govex add cp`
	if err := RunAdd([]string{"cp", srcFile, "--out", "core/ui", projDir}); err != nil {
		t.Fatalf("RunAdd cp failed: %v", err)
	}

	copiedPath := filepath.Join(projDir, "core", "ui", "Toast.gox")
	gotBytes, err := os.ReadFile(copiedPath)
	if err != nil {
		t.Fatalf("expected copied Toast.gox: %v", err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "// Custom Toast component\nmod ui\n") {
		t.Fatalf("expected mod feedback to be rewritten to mod ui while preserving leading comments, got:\n%s", got)
	}

	// 2. Verify no _mod.lock was created for vendored source code
	if _, err := os.Stat(filepath.Join(projDir, "_mod.lock")); !os.IsNotExist(err) {
		t.Fatalf("expected no _mod.lock for copied source, got err=%v", err)
	}

	// 3. Re-running without --force must refuse to overwrite user code
	if err := RunAdd([]string{"copy", srcFile, "--out", "core/ui", projDir}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error suggesting --force, got: %v", err)
	}

	// 4. Re-running with --force succeeds
	if err := RunAdd([]string{"copy", srcFile, "--out", "core/ui", "--force", projDir}); err != nil {
		t.Fatalf("RunAdd copy --force failed: %v", err)
	}

	// 5. Full Vex project check must pass with zero errors or warnings
	b, err := NewBuilder(projDir)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	if _, err := b.Check(); err != nil {
		t.Fatalf("project Check() failed after govex add cp: %v", err)
	}
}

func TestRunAddCopyLocalDirectoryCreatesNewModAlias(t *testing.T) {
	// Source folder containing multiple .gox + .css files and ignored metadata files
	srcDir := filepath.Join(t.TempDir(), "modals")
	if err := os.MkdirAll(filepath.Join(srcDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"_mod.gox":         "pkg {\n    name -> \"modals\"\n    entry -> \"./Confirm.gox\"\n}\n",
		"_mod.lock":        "{}",
		"go.mod":           "module github.com/acme/modals\n\ngo 1.22\n",
		".git/config":      "[core]",
		"Confirm.gox":      "mod old_modals\n\nexport component Confirm() {\n    return <dialog open><p>Confirm</p></dialog>\n}\n",
		"Prompt.gox":       "mod old_modals\n\nexport component Prompt() {\n    return <dialog open><p>Prompt</p></dialog>\n}\n",
		"modals.style.css": ".modal { padding: 16px; }\n",
	}
	for rel, content := range files {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "_mod.gox"), []byte("map {\n    root -> \"./core/App.gox\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appSrc := `mod app

from "dialogs" use { Confirm, Prompt }

export component App() {
    return <div><Confirm /><Prompt /></div>
}
`
	if err := os.WriteFile(filepath.Join(projDir, "core", "App.gox"), []byte(appSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Copy folder into `core/dialogs` with `--as dialogs`
	if err := RunAdd([]string{"cp", srcDir, "--out", "core/dialogs", "--as", "dialogs", projDir}); err != nil {
		t.Fatalf("RunAdd cp directory failed: %v", err)
	}

	// Package metadata (_mod.gox, _mod.lock, go.mod, .git) must NOT be copied into core/dialogs
	for _, skipped := range []string{"_mod.gox", "_mod.lock", "go.mod", ".git/config"} {
		if _, err := os.Stat(filepath.Join(projDir, "core", "dialogs", filepath.FromSlash(skipped))); !os.IsNotExist(err) {
			t.Errorf("expected %s to be skipped during directory copy", skipped)
		}
	}

	// _mod.gox must now map `dialogs -> "./core/dialogs/"`
	mf, err := modfile.Load(projDir)
	if err != nil {
		t.Fatalf("modfile.Load failed: %v", err)
	}
	if got := mf.Aliases["dialogs"]; got != "./core/dialogs/" {
		t.Fatalf("mf.Aliases[\"dialogs\"] = %q, want \"./core/dialogs/\"", got)
	}

	// Confirm project compiles cleanly via Check()
	b, err := NewBuilder(projDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check(); err != nil {
		t.Fatalf("Check() failed after directory copy: %v", err)
	}
}

func TestRunAddCopyFromRemoteSubpathAndInstalledAlias(t *testing.T) {
	// 1. Remote forge subpath pointing to a single `.gox` file (`github.com/acme/kit//components/Badge.gox@v0.1.0`)
	archive := buildTestTarGz(t, map[string]string{
		"kit-0.1.0/_mod.gox":             "pkg {\n    name -> \"kit\"\n    entry -> \"./entry.gox\"\n}\n",
		"kit-0.1.0/entry.gox":            "mod kit\nfrom \"components\" export { Badge }\n",
		"kit-0.1.0/components/Badge.gox": "mod components\n\nexport component Badge(label string = \"New\") {\n    return <span>{label}</span>\n}\n",
	})
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = forgeRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == "https://github.com/acme/kit/archive/refs/tags/v0.1.0.tar.gz" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(archive)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("not found")),
			Header:     make(http.Header),
		}, nil
	})

	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "_mod.gox"), []byte("map {\n    root -> \"./core/App.gox\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "core", "App.gox"), []byte("mod app\n\nfrom \"badges\" use { Badge }\n\nexport component App() {\n    return <Badge />\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := RunAdd([]string{"cp", "github.com/acme/kit//components/Badge.gox@v0.1.0", "--out", "core/badges", projDir}); err != nil {
		t.Fatalf("RunAdd cp remote single-file subpath failed: %v", err)
	}

	b, err := NewBuilder(projDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check(); err != nil {
		t.Fatalf("Check() failed after remote subpath copy: %v", err)
	}

	// 2. Registry short-name subpath (`kit//components/Badge.gox`)
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p/kit.json" {
			_, _ = w.Write([]byte(`{"name":"kit","repo":"https://github.com/acme/kit","description":"kit","author":"acme"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer regSrv.Close()
	t.Setenv("GOVEX_REGISTRY_URL", regSrv.URL)

	http.DefaultTransport = forgeRoundTrip(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.String(), regSrv.URL) {
			return transport.RoundTrip(req)
		}
		if req.URL.String() == "https://api.github.com/repos/acme/kit/tags?per_page=1" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`[{"name":"v0.1.0"}]`)),
				Header:     make(http.Header),
			}, nil
		}
		if req.URL.String() == "https://github.com/acme/kit/archive/refs/tags/v0.1.0.tar.gz" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(archive)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})

	if err := RunAdd([]string{"copy", "kit//components/Badge.gox", "--out", "core/badges2", projDir}); err != nil {
		t.Fatalf("RunAdd copy registry short-name subpath failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projDir, "core", "badges2", "Badge.gox")); err != nil {
		t.Fatalf("expected Badge.gox in core/badges2: %v", err)
	}
}

func TestRunAddCopyRejectsUnsafeOutPaths(t *testing.T) {
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "Card.gox")
	if err := os.WriteFile(srcFile, []byte("mod ui\nexport component Card() { return <div /> }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "_mod.gox"), []byte("map {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, badOut := range []string{"../outside", "/tmp/abs", ".gox/pkg/hack"} {
		if err := RunAdd([]string{"cp", srcFile, "--out", badOut, projDir}); err == nil {
			t.Errorf("expected RunAdd cp to reject unsafe --out %q", badOut)
		}
	}
}
