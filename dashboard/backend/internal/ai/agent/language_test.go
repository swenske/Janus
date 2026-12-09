package agent

import (
	"strings"
	"testing"
)

func TestLanguage(t *testing.T) {
	for q, want := range map[string]string{
		"Quels nœuds vois-tu et dans quel état sont-ils ?":      "French",
		"pourquoi le backend web est down sur edge-3 ?":         "French",
		"donne moi le contenu de la pre-release v2026.12.09-3":  "French",
		"Peux-tu analyser les perfs d'edge-1":                   "French",
		"Which servers are down on my nodes?":                   "English",
		"Why does the backend web return 503 errors?":           "English",
		"show me the config of edge-1":                          "English",
		"Warum ist der Server im Backend web nicht erreichbar?": "German",
		"¿Por qué el servidor está caído?":                      "Spanish",
		"Perché il server non risponde?":                        "Italian",
		"Waarom is de server niet bereikbaar?":                  "Dutch",
		"timeout http-keep-alive":                               "",
		"edge-1":                                                "",
		"":                                                      "",
		"503 Service Unavailable":                               "",
		"cD--":                                                  "",
		"Le serveur app1 renvoie des 503 depuis ce matin, que se passe-t-il ?":  "French",
		"What does sH-- mean in this log line: 10.0.0.1:5000 [09/Dec] fe be/s1": "English",
	} {
		if got := language(q); got != want {
			t.Errorf("language(%q) = %q, want %q", q, got, want)
		}
	}
}

func TestLanguageNote(t *testing.T) {
	if n := languageNote("Quels serveurs sont down ?"); !strings.Contains(n, "answer in French") {
		t.Errorf("note %q", n)
	}
	if n := languageNote("timeout client"); !strings.Contains(n, "language of the user's question") {
		t.Errorf("note %q", n)
	}
}
