package lang

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	got, err := Parse("en, Japanese fra,EN")
	if err != nil || !reflect.DeepEqual(got, []string{"en", "ja", "fr"}) {
		t.Errorf("%v %v", got, err)
	}
	if got, err := Parse("eng en-US english"); err != nil || !reflect.DeepEqual(got, []string{"en"}) {
		t.Errorf("%v %v", got, err)
	}
	if _, err := Parse("klingon"); err == nil {
		t.Error("accepted nonsense")
	}
}

func TestFind(t *testing.T) {
	for _, c := range []struct {
		text, name  string
		audio, subs []string
		multi       bool
	}{
		{"Film.1960.1080p.mkv", "Film", nil, nil, false},
		{"Film 1080p ENG ITA", "Film", []string{"en", "it"}, nil, false},
		{"Film.1080p\n🇬🇧 / 🇯🇵", "Film", []string{"en", "ja"}, nil, false},
		{"Film Japanese English Subs", "Film", []string{"ja"}, []string{"en"}, false},
		{"Film 720p ESub Hindi", "Film", []string{"hi"}, []string{"en"}, false},
		{"Audio: French\nSubs: English, German", "Film", []string{"fr"}, []string{"en", "de"}, false},
		{"Film MULTi 2160p", "Film", nil, nil, true},
		{"The.Italian.Thing.1080p.German", "The Italian Thing", []string{"de"}, nil, false},
		{"It is no de film", "Film", nil, nil, false},
	} {
		f := Find(c.text, c.name)
		if !reflect.DeepEqual(f.Audio, c.audio) || !reflect.DeepEqual(f.Subs, c.subs) || f.Multi != c.multi {
			t.Errorf("%q: %+v", c.text, f)
		}
	}
}

func TestTrack(t *testing.T) {
	for _, c := range []struct{ code, name, want string }{
		{"eng", "", "en"},
		{"en", "", "en"},
		{"en-GB", "", "en"},
		{"ENG", "Japanese", "en"},
		{"deu", "", "de"},
		{"ger", "", "de"},
		{"pt-BR", "", "pt"},
		{"nob", "", "no"},
		{"tam", "English", ""},
		{"und", "eng", "en"},
		{"", "EN", "en"},
		{"und", "English SDH", "en"},
		{"und", "[JPN] 2.0", "ja"},
		{"und", "Stereo", ""},
		{"", "", ""},
	} {
		if got := Track(c.code, c.name); got != c.want {
			t.Errorf("%q %q: %q instead of %q", c.code, c.name, got, c.want)
		}
	}
}
