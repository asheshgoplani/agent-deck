package web

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #3647: GET /api/files served PDFs as downloads, so a file link opened
// a blank tab. A small allowlist is served inline, and only when the
// extension and the file's leading bytes agree; the Content-Type always comes
// from the allowlist, never from the file. Everything else (HTML, SVG, XML,
// source code, a file whose bytes don't match its name) is a download typed
// application/octet-stream.

const (
	pdfBytes = "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n"
	// Most real PDFs carry a binary comment on line 2; main served these as
	// application/octet-stream attachments (the reported symptom).
	binaryPDF = "%PDF-1.7\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n"
	pngBytes  = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"
	jpegBytes = "\xff\xd8\xff\xe0\x00\x10JFIF\x00"
	gifBytes  = "GIF89a\x01\x00\x01\x00\x00\x00\x00;"
	webpBytes = "RIFF\x1a\x00\x00\x00WEBPVP8 \x0e\x00\x00\x00"
	htmlBody  = "<!doctype html><html><body><script>alert(document.domain)</script></body></html>"
)

func inlineFixture(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"report.pdf": pdfBytes,
		"scan.pdf":   binaryPDF,
		"shot.png":   pngBytes,
		"SHOT.PNG":   pngBytes,
		"photo.jpg":  jpegBytes,
		"photo.jpeg": jpegBytes,
		"anim.gif":   gifBytes,
		"pic.webp":   webpBytes,
		"notes.txt":  "hello\n",
		"README.md":  "# Title\n\n<b>not rendered</b>\n",
		"build.log":  "line 1\nline 2\n",
		"empty.txt":  "",

		// Never inline, whatever they hold.
		"report.html":   htmlBody,
		"page.htm":      htmlBody,
		"logo.svg":      `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		"feed.xml":      `<?xml version="1.0"?><x:script xmlns:x="http://www.w3.org/1999/xhtml">alert(1)</x:script>`,
		"page.xhtml":    htmlBody,
		"main.go":       "package main\n",
		"blob.bin":      "a\x00b",
		"real.pdf.html": pdfBytes,
		"shot.svg":      pngBytes,

		// Allowlisted names whose bytes disagree.
		"evil.png":   htmlBody,
		"evil.pdf":   htmlBody,
		"evil.jpg":   htmlBody,
		"evil.gif":   htmlBody,
		"evil.webp":  htmlBody,
		"png-as.jpg": pngBytes,
		"pdf-as.png": pdfBytes,
		"riff.webp":  "RIFF\x1a\x00\x00\x00WAVEfmt ",
		"binary.txt": "a\x00b",
		"latin1.log": "caf\xe9\n",
		"short.png":  "\x89PNG",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFilesRoute_InlineAllowlist_Issue3647(t *testing.T) {
	root := inlineFixture(t)
	srv := fileLinkServer([]string{root}, "")
	const text = "text/plain; charset=utf-8"
	const download = "application/octet-stream"
	cases := []struct {
		name, wantType string
		inline         bool
	}{
		{"report.pdf", "application/pdf", true},
		{"scan.pdf", "application/pdf", true},
		{"shot.png", "image/png", true},
		{"SHOT.PNG", "image/png", true},
		{"photo.jpg", "image/jpeg", true},
		{"photo.jpeg", "image/jpeg", true},
		{"anim.gif", "image/gif", true},
		{"pic.webp", "image/webp", true},
		{"notes.txt", text, true},
		{"README.md", text, true},
		{"build.log", text, true},
		{"empty.txt", text, true},

		{"report.html", download, false},
		{"page.htm", download, false},
		{"logo.svg", download, false},
		{"feed.xml", download, false},
		{"page.xhtml", download, false},
		{"main.go", download, false},
		{"blob.bin", download, false},
		{"real.pdf.html", download, false},
		{"shot.svg", download, false},

		{"evil.png", download, false},
		{"evil.pdf", download, false},
		{"evil.jpg", download, false},
		{"evil.gif", download, false},
		{"evil.webp", download, false},
		{"png-as.jpg", download, false},
		{"pdf-as.png", download, false},
		{"riff.webp", download, false},
		{"binary.txt", download, false},
		{"latin1.log", download, false},
		{"short.png", download, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rr := getFile(srv, method, filepath.Join(root, tc.name), nil)
				if rr.Code != http.StatusOK {
					t.Fatalf("%s: status %d: %s", method, rr.Code, rr.Body.String())
				}
				h := rr.Header()
				if got := h.Get("Content-Type"); got != tc.wantType {
					t.Errorf("%s: Content-Type %q, want %q", method, got, tc.wantType)
				}
				wantDisp := "attachment"
				if tc.inline {
					wantDisp = "inline"
				}
				if got := h.Get("Content-Disposition"); !strings.HasPrefix(got, wantDisp+";") {
					t.Errorf("%s: Content-Disposition %q, want %s", method, got, wantDisp)
				}
				if h.Get("X-Content-Type-Options") != "nosniff" {
					t.Errorf("%s: missing X-Content-Type-Options: nosniff", method)
				}
				csp := h.Get("Content-Security-Policy")
				if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
					t.Errorf("%s: Content-Security-Policy %q must keep default-src 'none' and frame-ancestors 'none'", method, csp)
				}
				// The sandbox stays for every type: Chrome's PDF viewer
				// renders under it (tests/web/e2e/file-links.spec.js).
				if !strings.Contains(csp, "sandbox") {
					t.Errorf("%s: Content-Security-Policy %q must keep sandbox", method, csp)
				}
				if strings.Contains(csp, "script-src") || strings.Contains(csp, "allow-scripts") {
					t.Errorf("%s: Content-Security-Policy %q must not allow script", method, csp)
				}
			}
		})
	}
}

// The body is the file unchanged, whatever it is served as: sniffing the
// head must rewind.
func TestFilesRoute_InlineServesWholeFile_Issue3647(t *testing.T) {
	root := inlineFixture(t)
	srv := fileLinkServer([]string{root}, "")
	for name, want := range map[string]string{"report.pdf": pdfBytes, "scan.pdf": binaryPDF, "pic.webp": webpBytes, "evil.png": htmlBody, "notes.txt": "hello\n"} {
		if rr := getFile(srv, http.MethodGet, filepath.Join(root, name), nil); rr.Body.String() != want {
			t.Errorf("%s: body %q, want %q", name, rr.Body.String(), want)
		}
	}
}
