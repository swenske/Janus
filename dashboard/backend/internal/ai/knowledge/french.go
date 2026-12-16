package knowledge

import "strings"

// The documentation is in English; the Controller's users often ask in
// French, and a small model searches with the question's own words
// ("mise à jour Janus") - which match nothing, or the wrong thing:
// "comment" is a HAProxy keyword. A query's French words are taken for
// their English ones (the documentation's vocabulary), its French
// grammar words left out. Words of the documentation itself (SSH,
// Controller, haproxy.cfg) are kept as they are.

// frPhrases first: several words for one meaning.
var frPhrases = strings.NewReplacer(
	"mettre à jour", " update upgrade ", "mise à jour", " update upgrade ", "mises à jour", " update upgrade ",
	"mot de passe", " password ", "mots de passe", " password ",
	"pare-feu", " firewall ", "retour arrière", " rollback ", "revenir en arrière", " rollback ",
	"code d'appairage", " pairing code ", "clé ssh", " ssh key ", "health check", " health check ",
	"état de terminaison", " termination state ", "états de terminaison", " termination state ",
	"se connecter", " connect login ", "ne répond plus", " unreachable lost ",
)

// frWords: a French word -> the documentation's words for it ("" =
// a grammar word, left out).
var frWords = map[string]string{
	"nœud": "node", "noeud": "node", "nœuds": "node", "noeuds": "node", "flotte": "fleet",
	"ajouter": "add", "ajout": "add", "nouveau": "new", "nouvelle": "new",
	"supprimer": "remove delete", "retirer": "remove", "enlever": "remove",
	"redémarrer": "reboot restart", "redémarrage": "reboot restart", "éteindre": "shutdown power",
	"sauvegarde": "backup", "sauvegardes": "backup", "restaurer": "restore", "restauration": "restore",
	"certificat": "certificate", "certificats": "certificate", "journaux": "logs", "journal": "log",
	"réseau": "network", "secours": "rescue", "récupérer": "recover rescue", "récupération": "recovery rescue",
	"connecter": "connect", "connexion": "connection login", "sécurité": "security", "démarrage": "boot",
	"démarrer": "boot start", "appairage": "pairing", "appairer": "pair pairing", "clé": "key", "clés": "key",
	"jeton": "token", "jetons": "token", "compte": "account", "comptes": "account", "droits": "role permission",
	"grappe": "cluster", "serveur": "server", "serveurs": "server", "délai": "timeout", "délais": "timeout",
	"vérification": "check", "vérifications": "check", "santé": "health", "paquets": "packets",
	"adresse": "address", "adresses": "address", "métriques": "metrics", "écoute": "listen", "écouter": "listen",
	"chiffrement": "encryption tls", "bibliothèque": "library", "échec": "failed failure", "échoue": "fails failed",
	"échoué": "failed", "emplacement": "slot", "installer": "install", "installation": "install",
	"usine": "factory", "mémoire": "memory", "noyau": "kernel", "paramètre": "parameter setting",
	"paramètres": "parameters settings", "règle": "rule", "règles": "rules", "état": "state status",
	"états": "state status", "garder": "keep", "conserver": "keep", "conservé": "kept", "gardé": "kept",
	"mettre": "", "jour": "", "protégée": "protected", "protégé": "protected", "port": "port",
	"signifie": "means", "sortie": "release", "publiée": "release", "dernière": "latest", "apporte": "",
	"erreur": "error", "erreurs": "error", "panne": "failure down", "tombé": "down", "fichier": "file",
	"fichiers": "file", "capturer": "capture", "trafic": "traffic", "équilibrage": "balance", "charge": "load",
	// grammar
	"comment": "", "je": "", "me": "", "un": "", "une": "", "le": "", "la": "", "les": "", "de": "", "du": "",
	"des": "", "à": "", "au": "", "aux": "", "sur": "", "dans": "", "et": "", "est": "", "il": "", "elle": "",
	"que": "", "quel": "", "quelle": "", "quels": "", "quelles": "", "qui": "", "quoi": "", "pour": "", "par": "",
	"avec": "", "ne": "", "pas": "", "plus": "", "après": "", "faire": "", "si": "", "ce": "", "cette": "",
	"ces": "", "mon": "", "ma": "", "mes": "", "son": "", "sa": "", "ses": "", "vers": "", "tourne": "",
	"peux": "", "peut": "", "puis": "", "dois": "", "faut": "", "quand": "", "où": "", "ou": "", "y": "",
	"en": "", "on": "", "nous": "", "vous": "", "tous": "", "toutes": "", "être": "", "été": "",
	"a-t-il": "", "est-elle": "", "est-il": "", "lui": "", "leur": "", "ça": "", "cela": "", "c'est": "",
}

// alsoEnglish are words of both languages: alone they don't make a
// query French ("http-check comment").
var alsoEnglish = map[string]bool{"comment": true, "on": true, "me": true, "port": true, "installation": true,
	"journal": true, "charge": true, "plus": true, "pas": true, "sa": true, "son": true, "en": true, "y": true, "a-t-il": false}

var elided = map[string]bool{"l": true, "d": true, "qu": true, "j": true, "n": true, "s": true, "c": true, "m": true, "jusqu": true, "lorsqu": true}

// english is a query's French words in the documentation's: the query
// itself when it has none.
func english(q string) string {
	l := strings.ToLower(q)
	l = strings.NewReplacer("’", "'", " ", " ").Replace(l)
	l = frPhrases.Replace(l)
	var out []string
	french := false
	for _, w := range strings.Fields(l) {
		w = strings.Trim(w, "?!.,;:«»\"()")
		if w == "" {
			continue
		}
		// l'API, d'un, qu'est-ce
		if p, rest, ok := strings.Cut(w, "'"); ok && elided[p] {
			french, w = true, rest
		}
		if en, ok := frWords[w]; ok {
			french = french || !alsoEnglish[w]
			if en != "" {
				out = append(out, en)
			}
			continue
		}
		out = append(out, w)
	}
	if !french {
		return q
	}
	return strings.Join(out, " ")
}
