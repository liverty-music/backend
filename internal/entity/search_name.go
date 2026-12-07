package entity

// SearchName returns the form of a name that Liverty Music's copy of the
// music catalog is searched in: [NormalizeName], with katakana folded to
// hiragana, so 「ヨルシカ」 and 「よるしか」 are the same name. The copy
// stores it for every catalog name and the search folds the query with it,
// so both sides come from this one function.
func SearchName(name string) string {
	folded := []rune(NormalizeName(name))
	for i, r := range folded {
		folded[i] = foldKatakana(r)
	}
	return string(folded)
}

// foldKatakana returns the hiragana for a katakana letter and r itself for any
// other rune. Katakana letters (ァ..ヶ) and the iteration marks (ヽ, ヾ) sit
// exactly 0x60 above their hiragana counterparts; the prolonged sound mark ー
// is shared by both scripts and stays.
func foldKatakana(r rune) rune {
	if (r >= 0x30A1 && r <= 0x30F6) || r == 0x30FD || r == 0x30FE {
		return r - 0x60
	}
	return r
}

// KatakanaFold returns the katakana that [SearchName] folds and, at the same
// positions, the hiragana it folds them to, for a database's translate(): a
// name stored only normalized (an Artist's known name) can then be matched in
// the search form without the database knowing the rule.
func KatakanaFold() (katakana, hiragana string) {
	var from, to []rune
	for r := rune(0x30A1); r <= 0x30FE; r++ {
		if f := foldKatakana(r); f != r {
			from, to = append(from, r), append(to, f)
		}
	}
	return string(from), string(to)
}
