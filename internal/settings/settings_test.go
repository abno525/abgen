package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAndSave(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".config/abgen/settings.toml")
	s, first, err := Read(file, home)
	if err != nil || !first || s != (Settings{Projects: home + "/Projects"}) {
		t.Fatalf("without a file: %+v %v %v", s, first, err)
	}
	want := Settings{Projects: home + "/Code", Domain: "example.org", Links: "abc", Catalog: home + "/list"}
	if err := Save(file, want); err != nil {
		t.Fatal(err)
	}
	if s, first, err = Read(file, home); err != nil || first || s != want {
		t.Errorf("%+v %v %v", s, first, err)
	}
	for text, ok := range map[string]bool{
		"projects = '~/Code'\ncatalog = '~/list'\ndomain = 'example.org'\nlinks = 'abc'": true,
		"domian = 'example.org'": false, // a typo must not go unnoticed
		"projects = '~'":         false,
		"domain = 'a b'":         false,
		"projects":               false,
	} {
		os.WriteFile(file, []byte(text), 0o600)
		if s, _, err := Read(file, home); (err == nil) != ok || ok && s != want || !ok && !strings.Contains(err.Error(), "settings.toml") {
			t.Errorf("%q: %+v %v", text, s, err)
		}
	}
	os.WriteFile(file, []byte("domain = 'example.org'"), 0o600)
	if s, first, _ := Read(file, home); first || s.Projects != home+"/Projects" {
		t.Errorf("the rest is as usual: %+v %v", s, first)
	}
}

func TestFolder(t *testing.T) {
	top := t.TempDir()
	home := filepath.Join(top, "ann")
	for _, d := range []string{"Code", ".config"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	os.WriteFile(filepath.Join(home, "file"), nil, 0o644)
	os.Symlink(home, filepath.Join(home, "me"))
	os.Symlink(filepath.Join(home, ".config"), filepath.Join(home, "conf"))
	os.Symlink(top, filepath.Join(top, "all"))
	for path, want := range map[string]string{
		"~/Code": home + "/Code", "~/Code/": home + "/Code", home + "/new/one": home + "/new/one", top + "/disk": top + "/disk",
		"": "", "Code": "", "../x": "", "~": "", "~/": "", "~/.": "", home: "", top: "", "/": "", "~/Code/..": "", "~/../": "",
		"~/.config": "", "~/.config/x": "", "~/a:b": "", "~/file": "", "~/file/x": "",
		"~/me": "", "~/conf": "", "~/conf/x": "", top + "/all": "", "~bob/x": "",
	} {
		if got, err := Folder(path, home); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v, want %q", path, got, err, want)
		}
	}
	for path, want := range map[string]string{home + "/Code": "~/Code", home: home, top + "/disk": top + "/disk", home + "x": home + "x"} {
		if got := Short(path, home); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
}

func TestDomain(t *testing.T) {
	for in, want := range map[string]string{"": "", " Example.ORG ": "example.org", "https://example.org/": "example.org", "*.example.org": "example.org", "sites.example.org": "sites.example.org"} {
		if got, err := Domain(in); got != want || err != nil {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"example", "a b.org", "example.org/x", "ann.workers.dev", "workers.dev", "-a.org", "ann@example.org"} {
		if got, err := Domain(in); err == nil {
			t.Errorf("%q was taken as %q", in, got)
		}
	}
}
