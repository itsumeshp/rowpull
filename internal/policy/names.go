package policy

import (
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

var (
	// personalTopics are the topics that say something personal. Their words are also
	// found inside of joined names. Words such as "note" and "code" are left out: they
	// are too short or too common.
	personalTopics = []string{"email", "ip", "identifier", "secret", "phone", "birth", "person", "address"}
	// joinedFirst can stand before such a word, and joinedLast after it. An id is not
	// among the last ones, because addressid is most likely the number of a row.
	joinedFirst = strings.Fields("home work office personal permanent current alternate alternative alt primary secondary other emergency " +
		"customer client user member employee student patient guest contact parent father mother spouse guardian owner " +
		"billing shipping delivery sender receiver registered bank credit debit access refresh")
	joinedLast = strings.Fields("no nos num number")
	// joinedParts maps a word of the topics to its parts, such as "accountno" to
	// "account no". plainWords are words that must stay as they are.
	joinedParts, plainWords = joinedVocabulary()
	// numbered are the words and phrases that mean the same with a number at the end.
	numbered = numberedPhrases()
	idWords  = strings.Fields("id uuid guid ulid")
)

func numberedPhrases() map[string]bool {
	out := map[string]bool{}
	for _, group := range topics {
		for _, phrase := range strings.Split(group.phrases, ", ") {
			switch {
			case strings.HasSuffix(phrase, " id") || isReferenceWord(phrase): // Such as code1.
			case group.topic == "unsure", slices.Contains(personalTopics, group.topic) && strings.Contains(phrase, " "):
				out[phrase] = true
			}
		}
	}
	return out
}

func joinedVocabulary() (parts map[string][]string, plain map[string]bool) {
	parts, plain = map[string][]string{}, map[string]bool{}
	for _, group := range topics {
		for _, phrase := range strings.Split(group.phrases, ", ") {
			words := strings.Fields(phrase)
			if len(words) == 1 {
				plain[phrase] = true
			}
			if slices.Contains(personalTopics, group.topic) && phrase != "device id" && phrase != "external id" {
				if word := strings.Join(words, ""); len(words) == 1 || parts[word] == nil {
					parts[word] = words // "email" is one word, although "e mail" is a phrase.
				}
			}
		}
	}
	for _, phrase := range idsOfPeople {
		words := strings.Fields(phrase.name)
		parts[strings.Join(words, "")] = words
	}
	return parts, plain
}

// nameWords returns the words of a column name. Unlike schema.Words it also knows
// names without separators, such as mobileno, and numbered ones, such as phone1.
// Only words that say something personal are taken apart, and only if every letter
// of the name is explained.
func nameWords(name string) []string {
	var out []string
	for _, w := range schema.Words(name) {
		out = append(out, takeApart(w)...)
	}
	return splitNumber(out)
}

// splitNumber takes the number off the end of names such as salary1 and contact_no2.
func splitNumber(words []string) []string {
	if len(words) == 0 || plainWords[words[len(words)-1]] {
		return words
	}
	last := words[len(words)-1]
	letters := strings.TrimRight(last, "0123456789")
	if letters == "" || letters == last {
		return words
	}
	split := append(slices.Clone(words[:len(words)-1]), letters)
	for i := range split {
		if numbered[strings.Join(split[i:], " ")] {
			return append(split, last[len(letters):])
		}
	}
	return words
}

// contactName recognises a contact, an emergencycontact or a contact_2. It can be a phone
// number, an address or a name, or the number of a row. A type that has no room for a
// phone number is left out.
func contactName(c schema.Column) bool {
	if c.Enum != nil || c.Boolean || c.Kind == schema.KindTemporal || c.Kind == schema.KindBit ||
		slices.Contains([]string{"set", "tinyint", "smallint", "mediumint", "year"}, strings.ToLower(c.DataType)) {
		return false
	}
	words := schema.Words(c.Name)
	for i := len(words) - 1; i >= 0; i-- {
		if letters := strings.TrimRight(words[i], "0123456789"); letters != "" {
			return strings.HasSuffix(letters, "contact")
		}
	}
	return false
}

func takeApart(word string) []string {
	if plainWords[word] {
		return []string{word}
	}
	letters := strings.TrimRight(word, "0123456789")
	digits := word[len(letters):]
	found, ok := joined(letters, false)
	if !ok {
		return []string{word}
	}
	if digits != "" {
		found = append(found, digits)
	}
	return found
}

// joined cuts text into known words. told says that one of them was personal already.
func joined(text string, told bool) ([]string, bool) {
	if text == "" {
		return nil, told
	}
	if told && slices.Contains(joinedLast, text) {
		return []string{text}, true
	}
	for n := len(text); n > 0; n-- {
		start := text[:n]
		words, personal := joinedParts[start]
		if !personal {
			if told || !slices.Contains(joinedFirst, start) {
				continue
			}
			words = []string{start}
		}
		if rest, ok := joined(text[n:], personal); ok {
			return append(slices.Clone(words), rest...), true
		}
	}
	return nil, false
}

// idsOfPeople are names that end like the number of a row, but as text they hold
// what a person types: an address or a login.
var idsOfPeople = []struct{ name, topic string }{{"email id", "email"}, {"mail id", "email"}, {"login id", "identifier"}}

// longestUUID is the length of a UUID as text. A column that has no room for more
// can hold the key of another row, and hardly an address.
const longestUUID = 36

// idOfPerson returns the topic of such a column, or "".
func idOfPerson(c schema.Column) string {
	if c.Kind != schema.KindString || c.Enum != nil || c.Length <= longestUUID {
		return ""
	}
	name := " " + strings.Join(nameWords(c.Name), " ")
	for _, id := range idsOfPeople {
		if strings.HasSuffix(name, " "+id.name) {
			return id.topic
		}
	}
	return ""
}

// namedID reports whether a column has no other name than id, uuid and the like.
func namedID(ref schema.ColumnRef) bool {
	words := nameWords(ref.Column().Name)
	return len(words) == 1 && slices.Contains(idWords, words[0])
}
