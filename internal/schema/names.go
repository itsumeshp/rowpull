package schema

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Words cuts snake_case, kebab-case and camelCase names into lower case words.
func Words(name string) []string {
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteByte(' ')
			continue
		}
		startsWord := i > 0 && unicode.IsUpper(r) &&
			(unicode.IsLower(runes[i-1]) || i+1 < len(runes) && unicode.IsUpper(runes[i-1]) && unicode.IsLower(runes[i+1]))
		if startsWord {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.Fields(b.String())
}

var irregular = map[string]string{
	"people": "person", "children": "child", "men": "man", "women": "woman", "mice": "mouse", "feet": "foot",
	"teeth": "tooth", "geese": "goose", "indices": "index", "vertices": "vertex", "matrices": "matrix",
	"criteria": "criterion", "quizzes": "quiz", "movies": "movie", "cookies": "cookie", "ties": "tie", "pies": "pie",
	"knives": "knife", "wives": "wife", "lives": "life", "leaves": "leaf", "loaves": "loaf", "thieves": "thief",
	"wolves": "wolf", "halves": "half", "shoes": "shoe", "caches": "cache", "axes": "axis", "aliases": "alias",
	"biases": "bias", "gases": "gas", "series": "series", "species": "species", "news": "news",
}

// Singular guesses the singular of a lower case English word. Words that are
// singular already stay as they are. It is only used to compare names, so a
// wrong result costs a missed guess and nothing else.
func Singular(word string) string {
	if s, ok := irregular[word]; ok {
		return s
	}
	end := func(suffixes ...string) bool {
		return slices.ContainsFunc(suffixes, func(s string) bool { return len(word) > len(s) && strings.HasSuffix(word, s) })
	}
	switch {
	case end("shelves", "selves", "calves", "elves"):
		return word[:len(word)-3] + "f"
	case end("ies"):
		return word[:len(word)-3] + "y"
	case end("lyses", "crises", "theses", "ptoses", "gnoses"):
		return word[:len(word)-2] + "is"
	case end("sses", "shes", "ches", "xes", "zes", "oes"):
		return word[:len(word)-2]
	case end("uses") && !end("ouses", "auses", "cuses"):
		return word[:len(word)-2]
	case end("ss", "us", "is"):
		return word
	case end("s"):
		return word[:len(word)-1]
	}
	return word
}

// NameKey turns words into a form in which singular and plural names, and names
// with and without separators, are equal.
func NameKey(words []string) string {
	var b strings.Builder
	for _, w := range words {
		b.WriteString(Singular(w))
	}
	return b.String()
}

var people = strings.Fields("user users customer customers employee employees person people contact contacts patient patients " +
	"member members student students staff author authors admin admins client clients guest guests lead leads driver drivers " +
	"recipient recipients teacher teachers doctor doctors applicant applicants candidate candidates subscriber subscribers " +
	"participant participants")

// IsPerson reports whether a lower case word stands for a kind of person.
func IsPerson(word string) bool { return slices.Contains(people, word) }

var typeName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_\\.:/-]{0,189}$`)

// LooksLikeTypeName reports whether a value of a type column looks like a class
// or alias name. Only such values may be printed: a column that was taken for a
// type column by mistake must not show its data.
func LooksLikeTypeName(value string) bool { return typeName.MatchString(value) }
