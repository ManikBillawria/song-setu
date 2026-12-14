package matcher

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/manikbillawria/song-setu/internal/domain"
)

var (
	parenSuffixPattern   = regexp.MustCompile(`(?i)\s*[\(\[](?:from\s+["']?[^)\]]*["']?|feat\.?[^)\]]*|ft\.?[^)\]]*|featuring[^)\]]*|remaster(?:ed)?[^)\]]*|official[^)\]]*|lyrics?[^)\]]*|audio[^)\]]*|video[^)\]]*|original\s+motion\s+picture[^)\]]*|soundtrack[^)\]]*)[\)\]]`)
	featSplitPattern     = regexp.MustCompile(`(?i)\s+(?:feat\.?|ft\.?|featuring)\s+.*$`)
	artistSplitPattern   = regexp.MustCompile(`(?i)\s*(?:,|&|\bx\b|\bfeat\.?\b|\bft\.?\b|\bfeaturing\b|\bwith\b)\s*`)
	nonAlnumSpacePattern = regexp.MustCompile(`[^\p{L}\p{N}\s]+`)
)

// Result holds the selected best candidate and confidence score.
type Result struct {
	Candidate  *domain.Track
	Confidence float64
	Reason     string
}

// Matcher scores candidate target tracks against a source track.
type Matcher struct {
	defaultThreshold float64
}

// New creates a Matcher with the given minimum confidence threshold [0, 1].
func New(defaultThreshold float64) *Matcher {
	if defaultThreshold <= 0 || defaultThreshold > 1 {
		defaultThreshold = 0.55
	}
	return &Matcher{defaultThreshold: defaultThreshold}
}

// BestMatch selects the highest-scoring candidate meeting the confidence threshold.
func (m *Matcher) BestMatch(source domain.Track, candidates []domain.Track, minConfidence float64) Result {
	threshold := m.defaultThreshold
	if minConfidence > 0 && minConfidence <= 1 {
		threshold = minConfidence
	}

	if len(candidates) == 0 {
		return Result{Reason: "no candidates returned"}
	}

	var bestIdx = -1
	var bestScore float64
	var bestReason string

	for i := range candidates {
		score, reason := m.Score(source, candidates[i])
		if score > bestScore {
			bestScore = score
			bestIdx = i
			bestReason = reason
		}
	}

	if bestIdx < 0 || bestScore < threshold {
		return Result{
			Confidence: roundScore(bestScore),
			Reason:     fmt.Sprintf("best candidate scored %.2f below threshold %.2f", bestScore, threshold),
		}
	}

	matched := candidates[bestIdx]
	return Result{
		Candidate:  &matched,
		Confidence: roundScore(bestScore),
		Reason:     bestReason,
	}
}

// Score computes a normalized similarity score in [0, 1] between source and candidate tracks.
func (m *Matcher) Score(source, candidate domain.Track) (float64, string) {
	if source.ISRC != "" && candidate.ISRC != "" && strings.EqualFold(source.ISRC, candidate.ISRC) {
		return 1.0, "exact ISRC match"
	}

	srcTitle := NormalizeTitle(source.Title)
	candTitle := NormalizeTitle(candidate.Title)
	titleSim := textSimilarity(srcTitle, candTitle)

	// Penalize remix/live/instrumental mismatch if source doesn't ask for it.
	if hasVersionModifier(candidate.Title) && !hasVersionModifier(source.Title) {
		titleSim *= 0.80
	}

	srcArtists := normalizeArtistTokens(source.Artists)
	candArtists := normalizeArtistTokens(candidate.Artists)
	artistSim := tokenOverlap(srcArtists, candArtists)

	// Sometimes YouTube Music puts the artist in the title like "Artist - Song".
	if artistSim == 0 && len(srcArtists) > 0 {
		candTitleTokens := tokenize(NormalizeText(candidate.Title))
		if overlap := tokenOverlap(srcArtists, candTitleTokens); overlap > 0 {
			artistSim = overlap * 0.75
		}
	}

	durSim := durationSimilarity(source.DurationSec, candidate.DurationSec)

	// Weighted composite score.
	var score float64
	switch {
	case len(srcArtists) > 0 && source.DurationSec > 0 && candidate.DurationSec > 0:
		score = 0.52*titleSim + 0.33*artistSim + 0.15*durSim
	case len(srcArtists) > 0:
		score = 0.60*titleSim + 0.40*artistSim
	case source.DurationSec > 0 && candidate.DurationSec > 0:
		score = 0.75*titleSim + 0.25*durSim
	default:
		score = titleSim
	}

	// Small album bonus when titles already align well.
	if source.Album != "" && candidate.Album != "" && titleSim >= 0.6 {
		albumSim := textSimilarity(NormalizeText(source.Album), NormalizeText(candidate.Album))
		if albumSim >= 0.7 {
			score = math.Min(1.0, score+0.05)
		}
	}

	reason := fmt.Sprintf("title=%.2f artist=%.2f duration=%.2f", titleSim, artistSim, durSim)
	return score, reason
}

// NormalizeTitle cleans common soundtrack/feature/remaster tags from a track title.
func NormalizeTitle(title string) string {
	cleaned := parenSuffixPattern.ReplaceAllString(title, " ")
	cleaned = featSplitPattern.ReplaceAllString(cleaned, "")
	return NormalizeText(cleaned)
}

// NormalizeText lowercases, strips punctuation, and collapses whitespace.
func NormalizeText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := nonAlnumSpacePattern.ReplaceAllString(b.String(), " ")
	return strings.Join(strings.Fields(cleaned), " ")
}

func normalizeArtistTokens(artists []string) []string {
	seen := make(map[string]struct{})
	var tokens []string
	for _, raw := range artists {
		parts := artistSplitPattern.Split(raw, -1)
		for _, part := range parts {
			for _, tok := range tokenize(NormalizeText(part)) {
				if _, ok := seen[tok]; !ok {
					seen[tok] = struct{}{}
					tokens = append(tokens, tok)
				}
			}
		}
	}
	return tokens
}

func tokenize(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Fields(s)
}

func textSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1.0
	}

	tokSim := tokenOverlap(tokenize(a), tokenize(b))
	levSim := levenshteinSimilarity(a, b)

	// Containment check helps when one side includes a subtitle.
	containBonus := 0.0
	if strings.Contains(a, b) || strings.Contains(b, a) {
		shorter := min(len(a), len(b))
		longer := max(len(a), len(b))
		if longer > 0 {
			containBonus = float64(shorter) / float64(longer)
		}
	}

	return math.Max(0.55*tokSim+0.45*levSim, containBonus*0.9)
}

func tokenOverlap(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	setA := make(map[string]struct{}, len(a))
	for _, t := range a {
		setA[t] = struct{}{}
	}
	setB := make(map[string]struct{}, len(b))
	for _, t := range b {
		setB[t] = struct{}{}
	}
	matches := 0
	for t := range setA {
		if _, ok := setB[t]; ok {
			matches++
		}
	}
	if matches == 0 {
		return 0
	}
	// Dice coefficient works well when one side lists extra featured artists.
	return float64(2*matches) / float64(len(setA)+len(setB))
}

func durationSimilarity(a, b int) float64 {
	if a <= 0 || b <= 0 {
		return 0.5 // neutral when missing
	}
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	switch {
	case diff <= 3:
		return 1.0
	case diff <= 8:
		return 0.85
	case diff <= 15:
		return 0.65
	case diff <= 30:
		return 0.35
	default:
		return 0.10
	}
}

func hasVersionModifier(title string) bool {
	lower := strings.ToLower(title)
	modifiers := []string{"remix", "lofi", "lo-fi", "slowed", "reverb", "instrumental", "karaoke", "live", "unplugged", "cover", "mashup", "sped up"}
	for _, mod := range modifiers {
		if strings.Contains(lower, mod) {
			return true
		}
	}
	return false
}

func levenshteinSimilarity(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 && lb == 0 {
		return 1
	}
	maxLen := max(la, lb)
	if maxLen == 0 {
		return 1
	}

	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			curr[j] = min(
				curr[j-1]+1,
				min(prev[j]+1, prev[j-1]+cost),
			)
		}
		prev, curr = curr, prev
	}
	return 1.0 - float64(prev[lb])/float64(maxLen)
}

func roundScore(v float64) float64 {
	return math.Round(v*1000) / 1000
}
