package contextpack

import "unicode"

// EstimateTokens 估算文字的 token 數：CJK 字算一個，其他字元每四個算一個。
func EstimateTokens(text string) int {
	tokens, other := 0, 0
	for _, r := range text {
		if isCJK(r) {
			tokens += flushOther(other) + 1
			other = 0
			continue
		}
		other++
		if other == 4 {
			tokens++
			other = 0
		}
	}
	return tokens + flushOther(other)
}

func flushOther(count int) int {
	if count == 0 {
		return 0
	}
	return 1
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}
