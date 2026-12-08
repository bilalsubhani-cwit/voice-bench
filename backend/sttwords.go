package main

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Word accuracy: what the caller said against what the speech-to-text heard. Both are brought to the
// same plain form first, so "75021", "7 5 0 2 1" and "seven five oh two one" are the same answer, and so
// are "OK" and "okay" or "john.smith@gmail.com" and "john dot smith at gmail dot com".

var (
	digitWords = map[string]string{"zero": "0", "oh": "0", "one": "1", "two": "2", "three": "3", "four": "4",
		"five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9"}
	teenWords = map[string]string{"ten": "10", "eleven": "11", "twelve": "12", "thirteen": "13", "fourteen": "14",
		"fifteen": "15", "sixteen": "16", "seventeen": "17", "eighteen": "18", "nineteen": "19"}
	tensWords = map[string]string{"twenty": "2", "thirty": "3", "forty": "4", "fifty": "5", "sixty": "6",
		"seventy": "7", "eighty": "8", "ninety": "9"}
	sameWords = map[string][]string{"ok": {"okay"}, "im": {"i", "am"}, "dont": {"do", "not"}, "cant": {"can", "not"},
		"cannot": {"can", "not"}, "wont": {"will", "not"}, "didnt": {"did", "not"}, "isnt": {"is", "not"},
		"its": {"it", "is"}, "thats": {"that", "is"}, "whats": {"what", "is"}, "youre": {"you", "are"},
		"ive": {"i", "have"}, "id": {"i", "would"}, "ill": {"i", "will"}, "were": {"we", "are"},
		"yeah": {"yes"}, "yep": {"yes"}, "nope": {"no"}, "mhm": {"yes"}, "gonna": {"going", "to"}, "wanna": {"want", "to"},
		"percent": {"%"}, "mister": {"mr"}, "doctor": {"dr"}, "street": {"st"}, "avenue": {"ave"}}
)

var (
	moneyRe   = regexp.MustCompile(`\$(\d+(?:\.\d+)?)`)
	ordinalRe = regexp.MustCompile(`\b(\d{1,2})(st|nd|rd|th)\b`)
	ordinals  = []string{"", "first", "second", "third", "fourth", "fifth", "sixth", "seventh", "eighth", "ninth", "tenth",
		"eleventh", "twelfth", "thirteenth", "fourteenth", "fifteenth", "sixteenth", "seventeenth", "eighteenth", "nineteenth"}
	tensNames = []string{"", "", "twenty", "thirty"}
)

// normWords is text as a list of plain words; numbers become one digit per word.
func normWords(text string) []string {
	text = strings.ToLower(text)
	text = moneyRe.ReplaceAllString(text, "$1 dollars")                 // $45 -> 45 dollars
	text = ordinalRe.ReplaceAllStringFunc(text, func(m string) string { // 21st -> twenty first
		n, _ := strconv.Atoi(ordinalRe.FindStringSubmatch(m)[1])
		switch {
		case n > 0 && n < 20:
			return ordinals[n]
		case n >= 20 && n < 40 && n%10 == 0:
			return strings.TrimSuffix(tensNames[n/10], "y") + "ieth"
		case n > 20 && n < 40:
			return tensNames[n/10] + " " + ordinals[n%10]
		}
		return m
	})
	var b strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		switch {
		case r == '@':
			b.WriteString(" at ")
		case r == '%':
			b.WriteString(" % ")
		case r == '.' && i > 0 && i+1 < len(runes) && unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1]):
			b.WriteString(" point ") // 3.5
		case r == '.' && i > 0 && i+1 < len(runes) && isWordRune(runes[i-1]) && isWordRune(runes[i+1]):
			b.WriteString(" dot ") // john.smith, gmail.com
		case r == '\'' || r == '’':
			// "don't" -> "dont"
		case isWordRune(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	var words []string
	for _, w := range strings.Fields(b.String()) {
		if alt, ok := sameWords[w]; ok {
			words = append(words, alt...)
			continue
		}
		words = append(words, w)
	}
	// Numbers: number words to digits, then every digit on its own.
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case digitWords[w] != "":
			out = append(out, digitWords[w])
		case teenWords[w] != "":
			out = append(out, splitDigits(teenWords[w])...)
		case tensWords[w] != "":
			if i+1 < len(words) && digitWords[words[i+1]] != "" && words[i+1] != "zero" && words[i+1] != "oh" {
				out = append(out, tensWords[w], digitWords[words[i+1]])
				i++
			} else {
				out = append(out, tensWords[w], "0")
			}
		case isNumber(w):
			out = append(out, splitDigits(w)...)
		default:
			out = append(out, w)
		}
	}
	return out
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isNumber(w string) bool {
	for _, r := range w {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return w != ""
}

func splitDigits(w string) []string {
	out := make([]string, 0, len(w))
	for _, r := range w {
		out = append(out, string(r))
	}
	return out
}

// wordErrors counts the words the speech-to-text got wrong (missed, added or changed) against the
// words said: the usual word error rate is errors / said.
func wordErrors(said, heard string) (errs, words int) {
	ref, hyp := normWords(said), normWords(heard)
	prev := make([]int, len(hyp)+1)
	cur := make([]int, len(hyp)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ref); i++ {
		cur[0] = i
		for j := 1; j <= len(hyp); j++ {
			cost := 1
			if ref[i-1] == hyp[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(hyp)], len(ref)
}
