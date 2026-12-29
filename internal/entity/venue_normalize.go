package entity

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

var (
	// venueWhitespaceRE matches runs of whitespace so they collapse to a single
	// ASCII space (NFKC has already folded full-width spaces to ASCII by then).
	venueWhitespaceRE = regexp.MustCompile(`\s+`)

	// venuePerformancePrefixRE strips a leading "〈city〉公演 ＠" location prefix,
	// e.g. "大阪公演 @フェスティバルホール" → "フェスティバルホール". NFKC has
	// already folded the full-width ＠ to an ASCII @ by the time this runs.
	venuePerformancePrefixRE = regexp.MustCompile(`^.*?公演\s*@\s*`)

	// japanesePrefectureBases are the 47 prefecture names without their
	// 都/道/府/県 suffix (北海道 keeps its 道 as it has no bare form). The
	// admin-area prefix strip fires ONLY for these tokens, so a venue whose own
	// name embeds a middle dot after a non-prefecture token — e.g.
	// "東京文化会館・大ホール" or "杉並公会堂・大ホール" — is preserved rather than
	// truncated to a generic residue like "大ホール". Truncating those would
	// silently collapse distinct same-date venues into one dedup key and, on the
	// pending-candidate path (which ignores start time), drop a genuinely-new concert
	// with no DB-level safety net.
	japanesePrefectureBases = []string{
		"北海道",
		"青森", "岩手", "宮城", "秋田", "山形", "福島",
		"茨城", "栃木", "群馬", "埼玉", "千葉", "東京", "神奈川",
		"新潟", "富山", "石川", "福井", "山梨", "長野",
		"岐阜", "静岡", "愛知", "三重",
		"滋賀", "京都", "大阪", "兵庫", "奈良", "和歌山",
		"鳥取", "島根", "岡山", "広島", "山口",
		"徳島", "香川", "愛媛", "高知",
		"福岡", "佐賀", "長崎", "熊本", "大分", "宮崎", "鹿児島", "沖縄",
	}

	// venueAreaPrefixRE strips a single leading "〈prefecture〉・" prefix, e.g.
	// "大阪・フェスティバルホール" → "フェスティバルホール" and
	// "大阪府・フェスティバルホール" → "フェスティバルホール". The optional
	// [都道府県] suffix lets a base match with or without its administrative
	// suffix; the strip requires the prefecture token to be immediately followed
	// by the middle dot, so non-prefecture facility names are never touched.
	venueAreaPrefixRE = regexp.MustCompile(`^(?:` + strings.Join(japanesePrefectureBases, "|") + `)[都道府県]?・`)
)

// prefectureSuffixes are the administrative suffixes a prefecture base may
// carry ("宮城県", "東京都", "大阪府").
const prefectureSuffixes = "都道府県"

// stripPrefectureLabels removes the prefecture labels a source prints before
// the venue name, until none is left:
//   - a leading "〈prefecture〉・" prefix ("大阪・フェスティバルホール"), and
//   - a leading prefecture name, with or without its 都/道/府/県 suffix,
//     followed by a space and the same prefecture name again, keeping the
//     second: an area label before a venue name starting with the same word,
//     as in "宮城 宮城 セキスイハイムスーパーアリーナ" or "大阪 大阪城ホール".
//
// Removing one can expose another ("宮城 宮城・X" becomes "宮城・X"), so it
// repeats until the name stops changing, which keeps the normalization
// idempotent. A prefecture word followed by a different word ("福岡 UNITEDLAB")
// or by no space ("大阪城ホール") is kept. Go's regexp has no back-reference,
// so the repeated label is found by a loop over [japanesePrefectureBases]; the
// data migration 20261201120000_collapse_repeated_prefecture_venue_names.sql
// corrects the stored names with a Postgres back-reference.
func stripPrefectureLabels(s string) string {
	for {
		next := strings.TrimSpace(venueAreaPrefixRE.ReplaceAllString(s, ""))
		next = dropRepeatedPrefecture(next)
		if next == s {
			return s
		}
		s = next
	}
}

// dropRepeatedPrefecture removes the first prefecture label of s when the
// label is followed by a space and the same prefecture again, and otherwise
// returns s unchanged.
func dropRepeatedPrefecture(s string) string {
	for _, base := range japanesePrefectureBases {
		label, ok := strings.CutPrefix(s, base)
		if !ok {
			continue
		}
		if r := []rune(label); len(r) > 0 && strings.ContainsRune(prefectureSuffixes, r[0]) {
			label = string(r[1:])
		}
		rest, ok := strings.CutPrefix(label, " ")
		if ok && strings.HasPrefix(rest, base) {
			return rest
		}
	}
	return s
}

// unannouncedVenueMarkers are the names that only say the venue is not yet
// announced, in the form [unannouncedVenueKey] gives them.
var unannouncedVenueMarkers = map[string]struct{}{
	"tba":           {},
	"tbd":           {},
	"tobeannounced": {},
	"comingsoon":    {},
	"staytuned":     {},
	"未定":            {},
	"後日発表":          {},
	"private":       {},
	"privateevent":  {},
}

// undisclosedPlace marks a venue that is decided but not made public, as in
// "横浜某所": any name containing it names no venue.
const undisclosedPlace = "某所"

// unannouncedVenueKey returns name without whitespace, punctuation and
// symbols and in lower case, the form in which a whole name is compared with
// [unannouncedVenueMarkers]: "-STAY TUNED-" becomes "staytuned".
func unannouncedVenueKey(name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// isUnannouncedVenue reports whether a normalized name only says that the
// venue is not yet announced: the whole name is one of the markers, or 未定 or
// 後日発表 with 会場 before it, 予定 after it, or both ("会場後日発表予定"), or
// it contains 某所. A real venue whose name contains a marker word, such as
// "TBA Hall Osaka" or "未定会館", is not one.
func isUnannouncedVenue(normalized string) bool {
	if strings.Contains(normalized, undisclosedPlace) {
		return true
	}
	key := unannouncedVenueKey(normalized)
	if _, ok := unannouncedVenueMarkers[key]; ok {
		return true
	}
	core := strings.TrimSuffix(strings.TrimPrefix(key, "会場"), "予定")
	return core == "未定" || core == "後日発表"
}

// NormalizeVenueName is the one normalization of a listed venue name: every
// comparison of venue names (an Event's listed venue name, a
// ConcertCandidate's, and the events Concert.Search returns) starts from it,
// so that formatting drift across discovery runs collapses to one identity.
// CJK radicals are replaced by their ideographs (NFKC leaves most of CJK
// Radicals Supplement as they are), full/half-width forms are NFKC-folded,
// whitespace is collapsed, a leading
// location prefix ("大阪・…" or "大阪公演 ＠…") is stripped, and a prefecture
// label that the venue name repeats ("宮城 宮城 …") is kept once. It is a
// best-effort heuristic — the event natural key
// `(venue_id, local_event_date, local_start_time)` remains the DB-level safety
// net for anything it fails to collapse.
//
// It returns "" for a name that is missing: a blank or whitespace-only name,
// a name of middle dots only (which "Same listed venue" ignores, so it would
// name no venue), and a name that only says the venue is not yet announced ("TBA",
// "-STAY TUNED-", "未定", "横浜某所"; see [isUnannouncedVenue]). An event with
// such a name is skipped like one with no venue name.
func NormalizeVenueName(name string) string {
	// NFKC folds full-width kana/ASCII and the full-width ＠ to canonical forms.
	s := norm.NFKC.String(replaceCJKRadicals(name))
	// Collapse internal/edge whitespace so spacing drift does not defeat the match.
	s = strings.TrimSpace(venueWhitespaceRE.ReplaceAllString(s, " "))
	// Strip a leading "〈city〉公演 ＠" prefix before the "〈area〉・" prefix, since the
	// former can itself contain a middle dot the latter would otherwise mis-strip.
	s = venuePerformancePrefixRE.ReplaceAllString(s, "")
	s = stripPrefectureLabels(s)
	if isUnannouncedVenue(s) || venueKeyOf(s) == "" {
		return ""
	}
	return s
}

// SameListedVenue reports whether two listed venue names name the same venue:
// they have the same [ListedVenueKey], so names that differ only in
// whitespace, middle-dot variants or Latin letter case match. A name that is
// missing gives "" and so equals another missing one.
func SameListedVenue(a, b string) bool {
	return ListedVenueKey(a) == ListedVenueKey(b)
}

// DateVenueKey is the key under which an event on date at the listed venue is
// matched with another: the local date and the venue as [ListedVenueKey]
// gives it.
// Every match of a discovered event against an existing, pending or other
// discovered event on (date, venue) uses it.
func DateVenueKey(date time.Time, listedVenueName string) string {
	return date.Format("2006-01-02") + "|" + ListedVenueKey(listedVenueName)
}

// venueMiddleDots are the middle-dot variants two notations of one venue name
// differ in; NFKC has already folded the half-width ･ to ・.
var venueMiddleDots = strings.NewReplacer("・", "", "·", "", "•", "", "‧", "", "∙", "", "⋅", "")

// ListedVenueKey returns the form in which two listed venue names are the same
// venue (Venue spec, "Same listed venue"): the normalization
// ([NormalizeVenueName]) with whitespace, middle-dot variants and Latin letter
// case ignored, so "渋谷CLUB QUATTRO" and "渋谷 CLUB QUATTRO", or "Zepp Haneda"
// and "ZEPP HANEDA", give one key. No other rule makes two names the same. It
// is "" for a venue not yet announced.
func ListedVenueKey(listedVenueName string) string {
	return venueKeyOf(NormalizeVenueName(listedVenueName))
}

// venueKeyOf is [ListedVenueKey] of an already normalized name.
func venueKeyOf(normalized string) string {
	s := strings.ToLower(normalized)
	s = venueMiddleDots.Replace(s)
	return strings.Join(strings.Fields(s), "")
}

// SelectByListedName picks, among venues of one admin area, the Venue listed
// under listedVenueName (Venue.GetByListedName): the first whose own listed
// venue name is the same venue ([SameListedVenue]), otherwise the first with
// such a name among its other listed venue names. It returns nil when there is
// none, and when listedVenueName is missing.
func SelectByListedName(listedVenueName string, venues []*Venue) *Venue {
	key := ListedVenueKey(listedVenueName)
	if key == "" {
		return nil
	}
	for _, v := range venues {
		if v.ListedVenueName != nil && ListedVenueKey(*v.ListedVenueName) == key {
			return v
		}
	}
	for _, v := range venues {
		for _, other := range v.OtherListedVenueNames {
			if ListedVenueKey(other) == key {
				return v
			}
		}
	}
	return nil
}

// SelectVenuePlace picks the place of the venue listed as listedVenueName
// among the places a search returned, most relevant first. When adminArea is
// the venue's first-level Area, only the places that can be inside it count,
// since a search also returns places of the same name elsewhere: the places
// whose address stands for that Area, or, when there is none, the places in
// its country whose address tells no Area. Among the counted places it picks
// the first whose name is the same venue under [ListedVenueKey], otherwise the
// most relevant. It returns nil when no place counts.
//
// hasListedName reports whether the picked place's name is the same venue as
// listedVenueName; a place picked only because it is the most relevant may be
// another venue. It is false when no place is picked.
func SelectVenuePlace(listedVenueName string, adminArea *string, places []*VenuePlace) (picked *VenuePlace, hasListedName bool) {
	if adminArea != nil {
		places = placesInArea(places, *adminArea)
	}
	if len(places) == 0 {
		return nil, false
	}
	if key := ListedVenueKey(listedVenueName); key != "" {
		for _, p := range places {
			if ListedVenueKey(p.Name) == key {
				return p, true
			}
		}
	}
	return places[0], false
}

// placesInArea returns, in their order, the places whose address stands for
// the first-level Area of code area, or, when there is none, those in the
// Area's country whose address tells no Area.
func placesInArea(places []*VenuePlace, area string) []*VenuePlace {
	country, _, _ := strings.Cut(area, "-")
	var inArea, inCountry []*VenuePlace
	for _, p := range places {
		switch {
		case p.AdminArea != nil:
			if *p.AdminArea == area {
				inArea = append(inArea, p)
			}
		case p.CountryCode == country:
			inCountry = append(inCountry, p)
		}
	}
	if len(inArea) > 0 {
		return inArea
	}
	return inCountry
}
