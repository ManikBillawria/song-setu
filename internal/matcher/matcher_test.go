package matcher

import (
	"testing"

	"github.com/manikbillawria/song-setu/internal/domain"
)

func TestBestMatch(t *testing.T) {
	m := New(0.55)

	tests := []struct {
		name        string
		source      domain.Track
		candidates  []domain.Track
		threshold   float64
		wantID      string
		minConf     float64
		expectNoHit bool
	}{
		{
			name: "normalized_title_beats_remix",
			source: domain.Track{
				ID:          "src-1",
				Title:       `Tum Hi Ho (From "Aashiqui 2")`,
				Artists:     []string{"Arijit Singh", "Mithoon"},
				Album:       "Aashiqui 2",
				DurationSec: 262,
			},
			candidates: []domain.Track{
				{ID: "yt-remix", Title: "Tum Hi Ho (Lofi Remix)", Artists: []string{"DJ Someone"}, DurationSec: 190},
				{ID: "yt-exact", Title: "Tum Hi Ho", Artists: []string{"Arijit Singh"}, Album: "Aashiqui 2", DurationSec: 263},
			},
			wantID:  "yt-exact",
			minConf: 0.85,
		},
		{
			name:   "isrc_shortcut",
			source: domain.Track{Title: "Different Regional Title", ISRC: "INS181301234"},
			candidates: []domain.Track{
				{ID: "target-1", Title: "Completely Different Name", ISRC: "ins181301234"},
			},
			wantID:  "target-1",
			minConf: 1.0,
		},
		{
			name:   "artist_in_youtube_title",
			source: domain.Track{Title: "Nadaan Parinde", Artists: []string{"Mohit Chauhan"}, DurationSec: 386},
			candidates: []domain.Track{
				{ID: "yt-np", Title: "Mohit Chauhan - Nadaan Parinde", Artists: []string{"T-Series"}, DurationSec: 385},
			},
			wantID:  "yt-np",
			minConf: 0.55,
		},
		{
			name:      "below_threshold_rejected",
			source:    domain.Track{Title: "Kesariya", Artists: []string{"Arijit Singh"}, DurationSec: 268},
			threshold: 0.75,
			candidates: []domain.Track{
				{ID: "wrong-song", Title: "Shape of You", Artists: []string{"Ed Sheeran"}, DurationSec: 234},
			},
			expectNoHit: true,
		},
		{
			name:        "empty_candidates",
			source:      domain.Track{Title: "Kesariya"},
			expectNoHit: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := m.BestMatch(tc.source, tc.candidates, tc.threshold)
			if tc.expectNoHit {
				if res.Candidate != nil {
					t.Fatalf("expected no match, got %+v (conf=%.2f)", res.Candidate, res.Confidence)
				}
				return
			}
			if res.Candidate == nil {
				t.Fatalf("expected match %s, got nil (%s)", tc.wantID, res.Reason)
			}
			if res.Candidate.ID != tc.wantID {
				t.Fatalf("expected %s, got %s (conf=%.2f)", tc.wantID, res.Candidate.ID, res.Confidence)
			}
			if res.Confidence < tc.minConf {
				t.Fatalf("expected confidence >= %.2f, got %.2f", tc.minConf, res.Confidence)
			}
		})
	}
}

func FuzzNormalizeTitle(f *testing.F) {
	seeds := []string{
		`Tum Hi Ho (From "Aashiqui 2")`,
		"Kesariya [Official Video] feat. Arijit Singh",
		"Song Title - Remastered 2024 (Audio)",
		"",
		"   ((()))   ",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		out := NormalizeTitle(input)
		if len(out) > len(input)+64 {
			t.Fatalf("unexpected expansion for %q -> %q", input, out)
		}
	})
}

func FuzzScore(f *testing.F) {
	f.Add("Kesariya", "Arijit Singh", 268, "Kesariya (From Brahmastra)", "Pritam, Arijit Singh", 269)
	f.Add("", "", 0, "", "", 0)
	f.Fuzz(func(t *testing.T, t1, a1 string, d1 int, t2, a2 string, d2 int) {
		m := New(0.55)
		score, _ := m.Score(
			domain.Track{Title: t1, Artists: []string{a1}, DurationSec: d1},
			domain.Track{Title: t2, Artists: []string{a2}, DurationSec: d2},
		)
		if score < 0 || score > 1 {
			t.Fatalf("score out of [0,1] bounds: %v", score)
		}
	})
}
