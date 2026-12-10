package agent

import (
	"strings"
	"unicode"
)

// A small model reads pages of English tool output and documentation
// after the user's question and answers in English (seen with a 20B
// local model asked in French): the turn's note names the question's
// language. Function words only - a question's own nouns (HAProxy,
// backend, timeout) are the same in every language.
var functionWords = map[string][]string{
	"English": {"the", "is", "are", "what", "why", "how", "which", "does", "do", "my", "of", "and", "to", "with",
		"not", "can", "this", "there", "it", "on", "for", "you", "was", "were", "has", "have", "from", "show", "me", "a", "an"},
	"French": {"le", "la", "les", "des", "est", "sont", "pourquoi", "comment", "quel", "quels", "quelle", "quelles", "mon",
		"mes", "du", "et", "pas", "avec", "dans", "une", "un", "ce", "cette", "ces", "il", "je", "tu", "vous", "sur", "pour",
		"qui", "que", "quoi", "peux", "peut", "est-ce", "au", "aux", "ou", "où", "donne", "moi", "y", "a", "ne", "se", "fait",
		"de", "ma", "ta", "sa", "ses", "nos", "vos", "leur", "leurs", "fais", "faire", "en", "si", "tous", "toutes", "sans",
		"depuis", "entre", "chez", "dis", "dis-moi", "fais-moi", "montre", "montre-moi", "regarde", "est-il", "sont-ils"},
	"German": {"der", "die", "das", "ist", "sind", "warum", "wie", "welche", "welcher", "mein", "meine", "und", "nicht",
		"mit", "ein", "eine", "ich", "du", "sie", "auf", "für", "was", "den", "dem", "des", "zu", "kann", "gibt", "es", "im"},
	"Spanish": {"el", "la", "los", "las", "es", "son", "por", "qué", "cómo", "cuál", "mi", "y", "no", "con", "en", "un",
		"una", "que", "para", "del", "puedes", "hay", "está", "están", "al", "de"},
	"Italian": {"il", "lo", "gli", "le", "è", "sono", "perché", "come", "quale", "mio", "e", "non", "con", "un", "una",
		"che", "per", "del", "della", "puoi", "ci", "sul", "nel"},
	"Portuguese": {"o", "os", "as", "é", "são", "por", "que", "como", "qual", "meu", "e", "não", "com", "um", "uma",
		"para", "do", "da", "dos", "das", "você", "há", "está", "no", "na", "de"},
	"Dutch": {"de", "het", "een", "is", "zijn", "waarom", "hoe", "welke", "mijn", "en", "niet", "met", "van", "op",
		"voor", "wat", "ik", "je", "er", "kan", "dit", "deze", "en"},
}

var wordLanguages = func() map[string][]string {
	m := map[string][]string{}
	for lang, ws := range functionWords {
		for _, w := range ws {
			m[w] = append(m[w], lang)
		}
	}
	return m
}()

// language is the language q is written in, "" when the words don't
// say it clearly (a keyword, a log line, a mix).
func language(q string) string {
	score := map[string]float64{}
	words := 0
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && r != '-' && r != '\''
	}) {
		// l'état, d'un, qu'il: the article's elision is French or Italian.
		if i := strings.IndexByte(w, '\''); i > 0 && i < len(w)-1 {
			for _, l := range []string{"French", "Italian"} {
				score[l] += 0.5
			}
			w = w[i+1:]
		}
		w = strings.Trim(w, "-'")
		if w == "" {
			continue
		}
		words++
		langs := wordLanguages[w]
		for _, l := range langs {
			// A word several languages share says less.
			score[l] += 1 / float64(len(langs))
		}
	}
	if strings.ContainsAny(q, "œçêèàùâîôûëï") {
		score["French"] += 1
	}
	if strings.ContainsAny(q, "ßäöü") {
		score["German"] += 1
	}
	if strings.ContainsAny(q, "ñ¿¡") {
		score["Spanish"] += 1
	}
	if strings.ContainsAny(q, "ãõ") {
		score["Portuguese"] += 1
	}
	best, second := "", 0.0
	for l, s := range score {
		if best == "" || s > score[best] || (s == score[best] && l < best) {
			if best != "" && score[best] > second {
				second = score[best]
			}
			best = l
		} else if s > second {
			second = s
		}
	}
	if best == "" || score[best] < 1.5 || score[best] < 1.5*second || words == 0 {
		return ""
	}
	return best
}

// languageNote is the turn's note's line about the answer's language.
func languageNote(q string) string {
	if l := language(q); l != "" {
		return "Language: the question is in " + l + " - answer in " + l + ", whatever language the tools and the documentation use."
	}
	return "Language: answer in the language of the user's question, whatever language the tools and the documentation use."
}
