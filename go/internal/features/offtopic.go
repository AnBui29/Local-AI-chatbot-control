package features

// Part 6: off-topic / gibberish detection, ported from shared/features/classify.py.

import "strings"

var offtopicHints = []string{
	"thoi tiet", "bong da", "bitcoin", "crypto", "chung khoan", "phim",
	"game", "nhac", "tinder", "gai", "sex", "18+", "kiem tien online",
	"chinh tri", "the thao",
}

var greetings = map[string]bool{
	"hi": true, "hello": true, "alo": true, "chao": true, "chao ban": true,
	"ok": true, "oke": true, "okay": true, "thanks": true, "cam on": true,
	"cam on ban": true, "da": true, "vang": true,
}

var vowelSet = map[rune]bool{'a': true, 'e': true, 'i': true, 'o': true, 'u': true, 'y': true}

const maxConsonantRun = 4

// IsGibberish detects keyboard mashing on lightly normalised text.
func IsGibberish(light string) bool {
	tokens := strings.Fields(light)
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		letters := onlyLetters(token)
		hasDigits := false
		for _, r := range token {
			if r >= '0' && r <= '9' {
				hasDigits = true
			}
		}
		if len(letters) < 2 {
			if hasDigits && len(letters) >= 1 {
				return true
			}
			continue
		}
		vowels := 0
		for _, r := range letters {
			if vowelSet[r] {
				vowels++
			}
		}
		if longestRun(letters, nil) >= 4 {
			return true
		}
		if len(letters) >= 6 && isRepeatingPattern(letters, 2, 3) {
			return true
		}
		if longestConsonantRun(letters) > maxConsonantRun {
			return true
		}
		if len(letters) >= 3 && vowels == 0 {
			return true
		}
		// Long keyboard mashing often repeats a single vowel ("akwfjakwfj").
		// Short real words with one vowel ("think", "might", "March") must not
		// be treated as gibberish.
		if len(letters) >= 10 && vowelKinds(letters) <= 1 && vowels*5 <= len(letters) {
			return true
		}
	}
	return false
}

// LooksOfftopic runs the deterministic checks; classifier is optional.
func LooksOfftopic(text string, productTerms, extraWords map[string]bool, classifier func(string) bool) bool {
	norm := Normalize(text)
	if norm == "" {
		return false
	}
	if greetings[norm] {
		return false
	}
	for term := range productTerms {
		if term != "" && strings.Contains(norm, term) {
			return false
		}
	}
	for word := range extraWords {
		if word != "" && strings.Contains(norm, word) {
			return true
		}
	}
	for _, hint := range offtopicHints {
		if strings.Contains(norm, hint) {
			return true
		}
	}
	if IsGibberish(NormalizeLight(text)) {
		return true
	}
	if classifier != nil {
		return classifier(text)
	}
	return false
}

func onlyLetters(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// longestRun returns the longest run of the same rune, or of a rune accepted by
// filter when filter is non-nil.
func longestRun(value string, filter func(rune) bool) int {
	best, current := 0, 0
	var previous rune
	for index, r := range []rune(value) {
		if index > 0 && r == previous {
			current++
		} else {
			current = 1
		}
		previous = r
		if filter == nil || filter(r) {
			if current > best {
				best = current
			}
		}
	}
	return best
}

func isRepeatingPattern(value string, unit, minRepeats int) bool {
	runes := []rune(value)
	if len(runes) < unit || len(runes)%unit != 0 || len(runes)/unit < minRepeats {
		return false
	}
	pattern := string(runes[:unit])
	for index := 0; index+unit <= len(runes); index += unit {
		if string(runes[index:index+unit]) != pattern {
			return false
		}
	}
	return true
}

func vowelKinds(value string) int {
	seen := map[rune]bool{}
	for _, r := range value {
		if vowelSet[r] {
			seen[r] = true
		}
	}
	return len(seen)
}

func longestConsonantRun(value string) int {
	best, current := 0, 0
	for _, r := range value {
		if vowelSet[r] {
			current = 0
			continue
		}
		current++
		if current > best {
			best = current
		}
	}
	return best
}
