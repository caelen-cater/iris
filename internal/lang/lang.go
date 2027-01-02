package lang

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Code, name, three letter codes, then countries whose flag stands for it
const table = `
en english eng GB US AU CA IE NZ
ja japanese jpn JP
fr french fre,fra FR
de german ger,deu DE AT
es spanish spa,esp ES MX AR
it italian ita IT
pt portuguese por PT BR
ru russian rus RU
ko korean kor KR
zh chinese chi,zho,cmn,yue CN TW HK
hi hindi hin IN
ar arabic ara SA AE EG
nl dutch dut,nld NL
pl polish pol PL
sv swedish swe SE
no norwegian nor,nob,nno NO
da danish dan DK
fi finnish fin FI
tr turkish tur TR
el greek gre,ell GR
he hebrew heb IL
uk ukrainian ukr UA
cs czech cze,ces CZ
hu hungarian hun HU
ro romanian rum,ron RO
th thai tha TH
vi vietnamese vie VN
id indonesian ind ID
`

var byWord, byCode, byFlag = load()

func load() (words, codes, flags map[string]string) {
	words, codes, flags = map[string]string{}, map[string]string{}, map[string]string{}
	for l := range strings.Lines(strings.TrimSpace(table)) {
		f := strings.Fields(l)
		words[f[1]] = f[0]
		codes[strings.ToUpper(f[0])] = f[0]
		for _, c := range strings.Split(f[2], ",") {
			codes[strings.ToUpper(c)] = f[0]
		}
		for _, c := range f[3:] {
			flags[c] = f[0]
		}
	}
	return
}

// Look up a name or code, regions like en-US count as the language
func known(w string) string {
	if w, _, _ = strings.Cut(strings.ReplaceAll(w, "_", "-"), "-"); byWord[strings.ToLower(w)] != "" {
		return byWord[strings.ToLower(w)]
	}
	return byCode[strings.ToUpper(w)]
}

// Track gives the language of a track in a video, from its code or else its name
func Track(code, name string) string {
	switch code = strings.ToLower(strings.TrimSpace(code)); code {
	case "", "und", "unk", "mis", "mul":
	default:
		return known(code)
	}
	words := letters.FindAllString(name, -1)
	if len(words) == 1 {
		return known(words[0])
	}
	if found := scan(name); len(found) > 0 {
		return found[0]
	}
	return ""
}

// Read a list like "en, Japanese" into two letter codes
func Parse(s string) ([]string, error) {
	var out []string
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		c := known(w)
		if c == "" {
			return nil, fmt.Errorf("%q isn't a language Iris knows, use codes like en, ja", w)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out, nil
}

type Found struct {
	Audio, Subs []string
	Multi       bool
}

var (
	subList  = regexp.MustCompile(`(?i)\bsub(?:title)?s?\s*[:=](.*)$`)
	subWord  = regexp.MustCompile(`(?i)\b([a-z]+)[ ._-]*sub(?:title)?(?:s|bed)?\b`)
	engSubs  = regexp.MustCompile(`(?i)\be-?subs?\b`)
	multiple = regexp.MustCompile(`(?i)\b(multi|dual)\b`)
	letters  = regexp.MustCompile(`[A-Za-z]+`)
)

// Pick languages out of a stream's description, ignoring the title itself
func Find(text string, names ...string) Found {
	for _, n := range names {
		if w := letters.FindAllString(n, -1); len(w) > 0 {
			text = regexp.MustCompile(`(?i)\b`+strings.Join(w, `[^\pL\n]+`)+`\b`).ReplaceAllString(text, " ")
		}
	}
	var f Found
	for l := range strings.Lines(text) {
		if m := subList.FindStringSubmatchIndex(l); m != nil {
			f.Subs = append(f.Subs, scan(l[m[2]:m[3]])...)
			l = l[:m[0]]
		}
		l = engSubs.ReplaceAllStringFunc(l, func(string) string {
			f.Subs = append(f.Subs, "en")
			return " "
		})
		l = subWord.ReplaceAllStringFunc(l, func(s string) string {
			f.Subs = append(f.Subs, scan(subWord.FindStringSubmatch(s)[1])...)
			return " "
		})
		f.Audio = append(f.Audio, scan(l)...)
		f.Multi = f.Multi || multiple.MatchString(l)
	}
	return f
}

func scan(s string) (out []string) {
	for _, w := range letters.FindAllString(s, -1) {
		if c := byWord[strings.ToLower(w)]; c != "" {
			out = append(out, c)
		} else if c := byCode[w]; c != "" && len(w) == 3 {
			// Two letter codes look too much like ordinary words
			out = append(out, c)
		} else if len(w) == 3 && strings.EqualFold(w, "eng") {
			out = append(out, "en")
		}
	}
	// A flag is a pair of regional indicator letters
	var pair []rune
	for _, r := range s {
		if r < 0x1F1E6 || r > 0x1F1FF {
			pair = nil
			continue
		}
		if pair = append(pair, r-0x1F1E6+'A'); len(pair) == 2 {
			if c := byFlag[string(pair)]; c != "" {
				out = append(out, c)
			}
			pair = nil
		}
	}
	return out
}
