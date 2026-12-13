package plugins

import (
	"path/filepath"
	"testing"
)

func TestUploadPath(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "job", "a b.pdf")
	for _, tc := range []struct{ remote, want string }{
		{"/shared", "/shared/job/a b.pdf"},
		{`D:\downloads`, "/D:/downloads/job/a b.pdf"},
	} {
		got, err := uploadPath(root, tc.remote, file)
		if err != nil || got != tc.want {
			t.Errorf("uploadPath(%q) = %q, %v", tc.remote, got, err)
		}
	}
	if _, err := uploadPath(root, "/shared", filepath.Join(root, "..", "secret")); err == nil {
		t.Fatal("accepted path outside JM data directory")
	}
}
