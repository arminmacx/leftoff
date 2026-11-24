package embed

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Word-piece settings of the model's tokenizer (tokenizer.json of
// all-MiniLM-L6-v2: BertNormalizer with lowercase, BertPreTokenizer,
// WordPiece).
const (
	unkToken          = "[UNK]"
	subwordPrefix     = "##"
	maxWordPieceRunes = 100 // longer words are a single unknown piece
)

// normalize does what the BERT normalizer does with lowercasing on: drop
// control characters, turn whitespace into spaces, put spaces around CJK
// ideographs, remove accents, lowercase.
func normalize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == 0 || r == 0xFFFD || isControl(r):
			continue
		case isBertSpace(r):
			b.WriteByte(' ')
		case isCJK(r):
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	var out strings.Builder
	for _, r := range norm.NFD.String(b.String()) {
		if unicode.Is(unicode.Mn, r) {
			continue // a combining accent
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

// isBertSpace: tab, newline and carriage return count as spaces, not
// control characters.
func isBertSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || unicode.Is(unicode.Zs, r)
}

func isControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
}

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0x20000 && r <= 0x2A6DF) ||
		(r >= 0x2A700 && r <= 0x2B73F) || (r >= 0x2B740 && r <= 0x2B81F) || (r >= 0x2B820 && r <= 0x2CEAF) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0x2F800 && r <= 0x2FA1F)
}

// isPunct: ASCII symbols and Unicode punctuation each become a word.
func isPunct(r rune) bool {
	if r < 128 {
		return (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126)
	}
	return unicode.IsPunct(r)
}

// preTokenize splits at whitespace and around every punctuation mark.
func preTokenize(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			flush()
		case isPunct(r):
			flush()
			words = append(words, string(r))
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

// wordPiece splits a word into the longest known pieces from the left;
// pieces after the first carry the "##" prefix. A word that can't be fully
// split is one unknown piece.
func wordPiece(word string, vocab map[string]int32, unk int32) []int32 {
	runes := []rune(word)
	if len(runes) > maxWordPieceRunes {
		return []int32{unk}
	}
	var ids []int32
	for start := 0; start < len(runes); {
		end := len(runes)
		found := int32(-1)
		for ; end > start; end-- {
			piece := string(runes[start:end])
			if start > 0 {
				piece = subwordPrefix + piece
			}
			if id, ok := vocab[piece]; ok {
				found = id
				break
			}
		}
		if found < 0 {
			return []int32{unk}
		}
		ids = append(ids, found)
		start = end
	}
	return ids
}
