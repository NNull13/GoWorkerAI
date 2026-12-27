package code

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
)

func packed(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	compressed := gzip.NewWriter(&b)
	archive := tar.NewWriter(compressed)
	for _, h := range headers {
		content := "#!/bin/sh\necho go version go1.99.1 test\n"
		if h.Typeflag == 0 {
			h.Typeflag, h.Size = tar.TypeReg, int64(len(content))
		}
		if err := archive.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := archive.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInstallGo(t *testing.T) {
	good := tar.Header{Name: "go/bin/go", Mode: 0o755}
	for _, tt := range []struct {
		name    string
		headers []tar.Header
		sum     string
		want    string
	}{
		{"complete", []tar.Header{{Name: "go/", Typeflag: tar.TypeDir}, good, {Name: "go/VERSION", Mode: 0o644}}, "", ""},
		{"another sum", []tar.Header{good}, strings.Repeat("0", 64), "not the version"},
		{"a path that leaves", []tar.Header{good, {Name: "go/../../x", Mode: 0o644}}, "", "unexpected path"},
		{"another folder", []tar.Header{{Name: "other/x", Mode: 0o644}}, "", "unexpected path"},
		{"a link", []tar.Header{good, {Name: "go/link", Linkname: "/etc", Typeflag: tar.TypeSymlink}}, "", "unexpected entry"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			data := packed(t, tt.headers...)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write(data) }))
			defer server.Close()
			sum := sha256.Sum256(data)
			w := New(t.TempDir(), nil)
			w.downloads, w.archive = server.URL+"/", &archive{hex.EncodeToString(sum[:]), int64(len(data))}
			if tt.sum != "" {
				w.archive.sum = tt.sum
			}
			err := w.InstallGo(t.Context())
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("error = %v, want %q", err, tt.want)
				}
				if left, _ := os.ReadDir(w.Dir); len(left) != 0 {
					t.Errorf("left behind %v", left)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if version, ok := versionOf(t.Context(), filepath.Join(w.Dir, "go", "bin", "go"), "version", oldestGo); !ok || version != "1.99.1" {
				t.Errorf("version = %q, %t", version, ok)
			}
		})
	}
}

func TestLanguagesNamesBoth(t *testing.T) {
	list := newWorkshop(t).Languages(t.Context())
	if len(list) != 2 || list[0].Name != functions.Go || list[1].Name != functions.Python || list[0].Path == "" {
		t.Errorf("languages = %+v", list)
	}
}
