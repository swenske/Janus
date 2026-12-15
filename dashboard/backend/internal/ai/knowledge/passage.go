package knowledge

import (
	"strings"
	"unicode"
)

// Passage is the part of a section that matches the query best, about
// n characters from the line where most of its words are - the start
// when nothing beats it. A small model reads the snippet and seldom the
// whole section: "cD" is 4 KB into "Stream state at disconnection".
func Passage(text, query string, n int) string {
	query = english(query)
	var words []string
	for _, w := range strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.'
	}) {
		if len([]rune(w)) >= 2 {
			words = append(words, w)
		}
	}
	lines := strings.Split(text, "\n")
	// A word on few lines tells more than one on many ("cD" against
	// "state").
	weight := make([]float64, len(words))
	for k, w := range words {
		for _, l := range lines {
			if wordIn(l, w, true) {
				weight[k]++
			}
		}
		if weight[k] > 0 {
			weight[k] = 1 / weight[k]
		}
	}
	best, bestScore := 0, 0.0
	for i, l := range lines {
		score := 0.0
		for k, w := range words {
			switch {
			case wordIn(l, w, false):
				score += 3 * weight[k] // its exact case: "cD", not "cd"
			case wordIn(l, w, true):
				score += weight[k]
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if bestScore == 0 || len(strings.Join(lines[:best], "\n")) < n/2 {
		return cut(text, n)
	}
	start := max(0, best-2)
	return "… " + cut(strings.Join(lines[start:], "\n"), n)
}

// wordIn: w in l as a whole word.
func wordIn(l, w string, fold bool) bool {
	if fold {
		l, w = strings.ToLower(l), strings.ToLower(w)
	}
	for i := 0; ; {
		j := strings.Index(l[i:], w)
		if j < 0 {
			return false
		}
		j += i
		before, after := j == 0 || !isWordByte(l[j-1]), j+len(w) == len(l) || !isWordByte(l[j+len(w)])
		if before && after {
			return true
		}
		i = j + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b == '-' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}
