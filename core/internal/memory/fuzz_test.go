package memory

import "testing"

// Any text may reach the stemmers and the FTS5 query.
func FuzzSearch(f *testing.F) {
	m := Open(f.TempDir())
	f.Cleanup(m.Close)
	if e := m.Enable(); e != nil {
		f.Fatal(e)
	}
	for _, s := range []string{"вебхука", `a" OR title:*`, "NEAR(a b)", "ё\u0308йИ\u0306", "HTTPServerУтф8", "'s ing ied yy", "日本語 ١٢٣", "\xff\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p := Project{Key: "p", Folder: "/p"}
		if _, e := m.Search(ctx, "", p, s, 5); e != nil {
			t.Fatal(e)
		}
		n, e := m.Add(ctx, "", p, Note{Title: "x " + s, Text: s + " y"})
		if e != nil {
			return // over a limit
		}
		if e = m.Delete(ctx, "", n.ID); e != nil {
			t.Fatal(e)
		}
	})
}
