package lsp

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func findUnused(diags []lspDiagnostic, symbol string) *lspDiagnostic {
	for i := range diags {
		if strings.Contains(diags[i].Message, symbol) && diags[i].Code == "H001" {
			return &diags[i]
		}
	}
	return nil
}

func TestUnusedImportDiagnostics(t *testing.T) {
	s := &Server{}
	t.Run("gox named import unused symbol", func(t *testing.T) {
		src := `mod app
from "ui" use { Card, Button }

export component App() {
	return <Card />
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "Button"); d == nil {
			t.Fatalf("expected unused Button, got %+v", diags)
		} else {
			if d.Severity != 4 {
				t.Errorf("severity = %d, want 4 (Hint)", d.Severity)
			}
			if len(d.Tags) != 1 || d.Tags[0] != 1 {
				t.Errorf("tags = %v, want [1]", d.Tags)
			}
			if d.Range.Start.Line != 1 {
				t.Errorf("range line = %d, want 1", d.Range.Start.Line)
			}
		}
		if d := findUnused(diags, "Card"); d != nil {
			t.Errorf("Card is used, must not be reported: %+v", d)
		}
	})

	t.Run("gox namespace unused", func(t *testing.T) {
		src := `mod app
from "ui" use ui

export component App() {
	return <div />
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "ui"); d == nil {
			t.Fatalf("expected unused ui, got %+v", diags)
		}
	})

	t.Run("go import unused", func(t *testing.T) {
		src := `mod app
import "strings"

export component App() {
	return <div />
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "strings"); d == nil {
			t.Fatalf("expected unused strings, got %+v", diags)
		}
	})

	t.Run("go import used", func(t *testing.T) {
		src := `mod app
import "strings"

export component App() {
	derived s = strings.ToUpper("hi")
	return <div>{s}</div>
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "strings"); d != nil {
			t.Errorf("strings is used, must not be reported: %+v", d)
		}
	})

	t.Run("usage inside comment or string does not count", func(t *testing.T) {
		src := `mod app
from "ui" use { Button }

// Button
export component App() {
	return <div>{"Button"}</div>
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "Button"); d == nil {
			t.Fatalf("Button is only in comments/strings; expected unused, got %+v", diags)
		}
	})

	t.Run("raw Go string with line comment marker", func(t *testing.T) {
		src := "mod app\n" +
			"from \"ui\" use { Card, Button }\n" +
			"export component App() { return <div>{`Button // text`}<Card /></div> }\n"
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "Button"); d == nil {
			t.Errorf("Button appears only in raw prose; expected H001, got %+v", diags)
		}
		if d := findUnused(diags, "Card"); d != nil {
			t.Errorf("Card is used after the raw string, got %+v", d)
		}
	})

	t.Run("raw Go string before component usage", func(t *testing.T) {
		src := "mod app\n" +
			"from \"ui\" use { Card, Button }\n" +
			"const prose = `Button // example\n" +
			"'single' and \"double\" quotes\n" +
			"/* literal trailing backslash \\`\n" +
			"export component App() { return <Card /> }\n"
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "Button"); d == nil {
			t.Errorf("Button appears only in raw prose; expected H001, got %+v", diags)
		}
		if d := findUnused(diags, "Card"); d != nil {
			t.Errorf("Card is used after the raw string, got %+v", d)
		}
	})

	t.Run("css and export ignored", func(t *testing.T) {
		src := `mod app
from "css" use "app.css"
from "components" export { Toast }

export component App() {
	return <div />
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if len(diags) != 0 {
			t.Errorf("expected no diagnostics for css/export, got %+v", diags)
		}
	})

	t.Run("aliased import uses alias", func(t *testing.T) {
		src := `mod app
from "ui/forms" use Input as TextInput

export component App() {
	return <TextInput />
}
`
		diags := s.unusedImportDiagnostics("file:///App.gox", src)
		if d := findUnused(diags, "TextInput"); d != nil {
			t.Errorf("TextInput is used via alias, must not be reported: %+v", d)
		}
		if d := findUnused(diags, "Input"); d != nil {
			t.Errorf("Input is imported as alias TextInput; local name is TextInput, must not be reported as Input: %+v", d)
		}
	})
}

func TestStripCommentsAndStringsPreservesRawStringLayout(t *testing.T) {
	// The backslash before the closing backtick is part of the raw string.
	src := "x := `//\n\n/*\n\\` + y"
	want := "x :=    \n\n  \n   + y"
	if got := stripCommentsAndStrings(src); got != want {
		t.Errorf("stripCommentsAndStrings(%q) = %q, want %q", src, got, want)
	}
}

func TestUnusedNamedImportPublishedOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { ui -> "./Button.gox" }`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Button.gox"), []byte("mod ui\nexport component Button() { return <div /> }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewServer(bytes.NewBuffer(nil), &out)
	srv.gopls = nil
	src := `mod app
from "ui" use { Button }
export component App() { return <div /> }
`
	diags := openForCodeActions(t, srv, &out, pathToFileURI(filepath.Join(dir, "App.gox")), src)
	if len(diags) != 1 || len(diagnosticsWithCode(diags, "H001")) != 1 {
		t.Fatalf("expected the unused import hint only, got %#v", diags)
	}
}

func TestUnusedImportsWithApostropheInJSXText(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { ui -> "./Button.gox" }`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Button.gox"), []byte("mod ui\nexport component Button() { return <div /> }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewServer(bytes.NewBuffer(nil), &out)
	srv.gopls = nil
	src := `mod app
from "ui" use { Button }
import "fmt"

export component App() {
	return (
		<div>
			<p>Here's where your finances stand this month.</p>
			<span>{fmt.Sprintf("%d", 42)}</span>
			<Button />
		</div>
	)
}
`
	diags := openForCodeActions(t, srv, &out, pathToFileURI(filepath.Join(dir, "App.gox")), src)
	if got := diagnosticsWithCode(diags, "H001"); len(got) != 0 {
		t.Fatalf("expected zero H001 unused-import diagnostics after JSX apostrophe, got %#v", got)
	}
}
