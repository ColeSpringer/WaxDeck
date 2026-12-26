package match

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/colespringer/waxdeck/server/internal/sourcenoise"
)

// normalize lowercases, folds common Latin diacritics to ASCII, replaces
// punctuation with spaces and collapses runs of whitespace, so string
// distance compares words rather than typography.
func normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if folded := sourcenoise.Fold(r); folded != r {
			b.WriteRune(folded)
			continue
		}
		switch {
		case r == '&':
			b.WriteString(" and ")
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// stripFeat removes the featured artist clauses from a raw title or artist
// ("Song (feat. Someone)" and "Song" compare equal). Only the clause goes: a
// group opening with the marker goes whole, a marker later in a group takes
// the rest of that group, and one outside any group runs to the next group,
// " - " tail or the end. What follows names the recording ("(Live)", "(X
// Remix)", " - Live at X") and stays compared. Markers are whole words after
// at least one other; "with" is deliberately absent because it is too common
// a genuine title word to cut on.
func stripFeat(s string) string {
	for {
		start, end, ok := featClause(s)
		if !ok {
			return s
		}
		s = s[:start] + " " + s[end:]
	}
}

// featTails end a featured artist clause outside any group.
var featTails = []string{" - ", " \u2013 ", " \u2014 "}

// featClause locates the first featured artist clause in s as stripFeat cuts
// it.
func featClause(s string) (start, end int, ok bool) {
	// opens are the groups still open, and worded whether each holds a word
	// yet.
	var (
		opens  []int
		worded []bool
		seen   bool
	)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case isOpenBracket(r):
			opens, worded = append(opens, i), append(worded, false)
		case isCloseBracket(r):
			if len(opens) > 0 {
				opens, worded = opens[:len(opens)-1], worded[:len(worded)-1]
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			j := wordEnd(s, i)
			if seen && isFeatMarker(s[i:j]) {
				top := len(opens) - 1
				if top < 0 {
					return i, clauseEnd(s, j), true
				}
				closing := groupEnd(s, j)
				if worded[top] {
					return i, closing, true
				}
				return opens[top], min(closing+1, len(s)), true
			}
			seen = true
			if len(worded) > 0 {
				worded[len(worded)-1] = true
			}
			i = j
			continue
		}
		i += size
	}
	return 0, 0, false
}

func isFeatMarker(word string) bool {
	switch strings.ToLower(word) {
	case "feat", "featuring", "ft":
		return true
	}
	return false
}

func isOpenBracket(r rune) bool  { return r == '(' || r == '[' || r == '{' }
func isCloseBracket(r rune) bool { return r == ')' || r == ']' || r == '}' }

// wordEnd is the end of the run of letters and digits starting at i.
func wordEnd(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			break
		}
		i += size
	}
	return i
}

// groupEnd is the index of the bracket closing the group open at i, len(s)
// when nothing closes it.
func groupEnd(s string, i int) int {
	depth := 1
	for ; i < len(s); i++ {
		switch r := rune(s[i]); {
		case isOpenBracket(r):
			depth++
		case isCloseBracket(r):
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

// clauseEnd is where a clause outside any group ends, from i on: the next
// group, the next " - " tail, or the end.
func clauseEnd(s string, i int) int {
	end := len(s)
	if at := strings.IndexAny(s[i:], "([{"); at >= 0 {
		end = i + at
	}
	for _, sep := range featTails {
		if at := strings.Index(s[i:end], sep); at >= 0 {
			end = i + at
		}
	}
	return end
}

// editionWords are the trailing words stripEdition may remove from a
// normalized album title. Parentheses are already spaces after
// normalize, so "Album (Deluxe Edition)" arrives as trailing words and
// "album deluxe edition" compares closely with "album" without erasing
// genuine title words.
var editionWords = []string{
	"deluxe", "edition", "remaster", "remastered", "expanded", "anniversary",
	"bonus", "version", "reissue", "special", "disc", "mono", "stereo",
}

func stripEdition(s string) string {
	words := strings.Fields(s)
	end := len(words)
	for end > 0 {
		w := words[end-1]
		if isEditionWord(w) || isYear(w) {
			end--
			continue
		}
		break
	}
	if end == 0 || end == len(words) {
		return s
	}
	return strings.Join(words[:end], " ")
}

func isEditionWord(w string) bool {
	return slices.Contains(editionWords, w)
}

func isYear(w string) bool {
	if len(w) != 4 {
		return false
	}
	for _, r := range w {
		if r < '0' || r > '9' {
			return false
		}
	}
	return w[0] == '1' || w[0] == '2'
}

// levenshtein returns the edit distance between two strings by rune.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// stringDist returns a normalized edit distance in [0,1] between two raw
// strings, comparing their normalized forms. Two empty strings are
// identical; one empty side is maximally distant.
func stringDist(a, b string) float64 {
	na, nb := normalize(a), normalize(b)
	if na == nb {
		return 0
	}
	if na == "" || nb == "" {
		return 1
	}
	d := levenshtein(na, nb)
	longest := len([]rune(na))
	if l := len([]rune(nb)); l > longest {
		longest = l
	}
	return float64(d) / float64(longest)
}

// titleDist compares track or artist strings, forgiving a featured artist
// clause on either side. With a clause on both sides what is left decides:
// the plain distance would spread a "(Live)" one side adds over both
// clauses' length.
func titleDist(a, b string) float64 {
	d := stringDist(a, b)
	if d == 0 {
		return 0
	}
	sa, sb := stripFeat(a), stripFeat(b)
	if s := stringDist(sa, sb); s < d || (sa != a && sb != b) {
		d = s
	}
	return d
}

// albumDist compares album titles, forgiving edition and remaster
// suffixes on either side at a small penalty so the plain title still
// wins a tie against the annotated one.
func albumDist(a, b string) float64 {
	d := stringDist(a, b)
	if d == 0 {
		return 0
	}
	const editionPenalty = 0.05
	if s := stringDist(stripEdition(normalize(a)), stripEdition(normalize(b))); s+editionPenalty < d {
		d = s + editionPenalty
	}
	return d
}
