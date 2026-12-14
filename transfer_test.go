package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmiqpl/blog/internal/store"
)

func transferDB(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestImportConflict(t *testing.T) {
	auto := "title: Go 入门"
	explicit := "title: explicit\nslug: Go-入门"
	for _, tc := range []struct {
		name, first, second string
		existing            bool
	}{
		{"two generated", auto, "title: Go-入门", false},
		{"generated first", auto, explicit, false},
		{"explicit first", explicit, auto, false},
		{"existing", "title: revised\nslug: kept", auto, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			st := transferDB(t, path)
			dir := t.TempDir()
			if _, err := st.CreatePost(store.PostInput{Title: "original", Slug: "kept", Content: "original", Published: true}); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.existing {
				if _, err := st.CreatePost(store.PostInput{Title: "Go 入门", Content: "old"}); err != nil {
					t.Fatal(err)
				}
				want++
			}
			for i, h := range []string{tc.first, tc.second} {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.md", i)), []byte("---\n"+h+"\n---\nnew"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := cmdImport([]string{"-db", path, dir})
			if err == nil || !strings.Contains(err.Error(), "Go-入门") || !strings.Contains(err.Error(), ".md") {
				t.Errorf("missing conflict details: %v", err)
			}
			posts, err := st.AllPosts()
			if err != nil || len(posts) != want {
				t.Fatalf("posts=%d err=%v", len(posts), err)
			}
			for _, p := range posts {
				if p.Content == "new" {
					t.Fatal("partial write", p.Slug)
				}
			}
		})
	}
}

func TestExplicitImportUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	dir := t.TempDir()
	for _, body := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(dir, "in.md"), []byte("---\ntitle: T\nslug: fixed\n---\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmdImport([]string{"-db", path, dir}); err != nil {
			t.Fatal(err)
		}
	}
	posts, err := transferDB(t, path).AllPosts()
	if err != nil || len(posts) != 1 || posts[0].Content != "two" {
		t.Fatalf("posts=%v err=%v", posts, err)
	}
}

func legacySlug(t *testing.T, path string, id int64, slug string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE posts SET slug=? WHERE id=?`, slug, id); err != nil {
		t.Fatal(err)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st := transferDB(t, path)
	dir := t.TempDir()
	when := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	slugs := []string{"Go", "go", "_private", strings.Repeat("中", 120), "legacy"}
	for _, slug := range slugs {
		id, err := st.CreatePost(store.PostInput{Title: `"A: B"`, Slug: slug, Content: "body:" + slug, Summary: "line1\nline2", Tags: []string{"one,two"}, Published: slug != "_private", CreatedAt: when})
		if err != nil {
			t.Fatal(err)
		}
		if slug == "legacy" {
			legacySlug(t, path, id, "Go 入门")
		}
	}
	if err := cmdExport([]string{"-db", path, dir}); err != nil {
		t.Fatal(err)
	}
	if err := cmdExport([]string{"-db", path, dir}); err == nil {
		t.Error("export overwrote existing files")
	}
	dst := filepath.Join(t.TempDir(), "restored")
	if err := cmdImport([]string{"-db", dst, dir}); err != nil {
		t.Fatal(err)
	}
	posts, err := transferDB(t, dst).AllPosts()
	if err != nil || len(posts) != len(slugs) {
		t.Fatalf("posts=%d err=%v", len(posts), err)
	}
	for _, p := range posts {
		old := p.Slug
		if old == "Go-入门" {
			old = "legacy"
		}
		if p.Slug == "legacy" || p.Content != "body:"+old || p.Title != `"A: B"` || p.Summary != "line1\nline2" || len(p.Tags) != 1 || p.Tags[0].Name != "one,two" || p.Published != (old != "_private") || !p.CreatedAt.Equal(when) {
			t.Errorf("restored %+v", p)
		}
	}
	if _, err := st.GetPostBySlug("Go 入门"); err != nil {
		t.Fatal("source changed", err)
	}
}

func TestRestoreHiddenExportDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".export")
	path := filepath.Join(t.TempDir(), "source.db")
	st := transferDB(t, path)
	if _, err := st.CreatePost(store.PostInput{Title: "Draft", Content: " \n"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdExport([]string{"-db", path, dir}); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "restored.db")
	if err := cmdImport([]string{"-db", dst, dir}); err != nil {
		t.Fatal(err)
	}
	posts, err := transferDB(t, dst).AllPosts()
	if err != nil || len(posts) != 1 || posts[0].Content != " \n" || posts[0].Published {
		t.Fatalf("restored=%v, err=%v", posts, err)
	}
}

func TestLegacyExportConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st := transferDB(t, path)
	dir := t.TempDir()
	id, err := st.CreatePost(store.PostInput{Title: "Legacy", Content: "a"})
	if err != nil {
		t.Fatal(err)
	}
	legacySlug(t, path, id, "Go 入门")
	if _, err := st.CreatePost(store.PostInput{Title: "Go 入门", Content: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdExport([]string{"-db", path, dir}); err == nil {
		t.Fatal("expected mapped slug collision")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("partial export: %v %v", files, err)
	}
}
