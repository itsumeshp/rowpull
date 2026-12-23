package schema

import "testing"

func TestSingular(t *testing.T) {
	for plural, want := range map[string]string{
		"users": "user", "categories": "category", "people": "person", "children": "child", "addresses": "address",
		"boxes": "box", "branches": "branch", "bookshelves": "bookshelf", "statuses": "status", "houses": "house",
		"causes": "cause", "movies": "movie", "analyses": "analysis", "diagnoses": "diagnosis", "quizzes": "quiz", "news": "news", "series": "series",
		"status": "status", "address": "address", "user": "user", "indices": "index", "caches": "cache", "s": "s",
	} {
		if got := Singular(plural); got != want {
			t.Errorf("Singular(%q) = %q, want %q", plural, got, want)
		}
	}
	if a, b := NameKey(Words("orderItems")), NameKey(Words("order_item")); a != b {
		t.Errorf("%q and %q should be equal", a, b)
	}
}

func TestLooksLikeTypeName(t *testing.T) {
	for value, want := range map[string]bool{
		`App\Models\Order`: true, "page": true, "order-item": true, "": false, "Ann Smith": false, "a@example.test": false, "42": false,
	} {
		if got := LooksLikeTypeName(value); got != want {
			t.Errorf("%q: got %v", value, got)
		}
	}
}
