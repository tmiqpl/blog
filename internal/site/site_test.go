package site

import (
	"testing"

	"github.com/tmiqpl/blog/internal/store"
)

func TestLoadExplicitEmpty(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	defaults := Info{Title: "blog", GitHub: "https://github.com/", Email: "hello@example.com", ICP: "default"}
	if got := Load(st, defaults); got != defaults {
		t.Fatalf("defaults: %+v", got)
	}
	for _, want := range []Info{{Title: "blog", Email: "new@example.com", GitHub: "https://github.com/user", ICP: "custom"}, {Title: "blog"}} {
		if err := st.SetSettings(want.ToSettings()); err != nil {
			t.Fatal(err)
		}
		if got := Load(st, defaults); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if err := st.MarkInitialized(); err != nil {
			t.Fatal(err)
		}
	}
}
