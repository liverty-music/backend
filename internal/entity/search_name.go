package entity

// SearchName returns the form of a name that Liverty Music's copy of the
// music catalog is searched in: [NormalizeName], with katakana folded to
// hiragana, so 「ヨルシカ」 and 「よるしか」 are the same name. The copy
// stores it for every catalog name and the search folds the query with it,
// so both sides come from this one function.
func SearchName(name string) string {
	folded := []rune(NormalizeName(name))
	for i, r := range folded {
		// Katakana letters (ァ..ヶ) and the iteration marks (ヽ, ヾ) sit
		// exactly 0x60 above their hiragana counterparts; the prolonged
		// sound mark ー is shared by both scripts and stays.
		if (r >= 0x30A1 && r <= 0x30F6) || r == 0x30FD || r == 0x30FE {
			folded[i] = r - 0x60
		}
	}
	return string(folded)
}
