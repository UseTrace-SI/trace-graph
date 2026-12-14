package embed

import (
	"hash/fnv"
	"math"
	"testing"
)

func TestEmbedSplitsIdentifiers(t *testing.T) {
	if got := Cosine(Embed("analyze repo"), Embed(SymbolText("graph/index.go", "AnalyzeRepo", ""))); got < 0.5 {
		t.Fatalf("split identifier words do not match: %f", got)
	}
	if got := Cosine(Embed("index"), Embed(SymbolText("graph/index.go", "Unrelated", ""))); got <= 0 {
		t.Fatalf("file path words are not embedded: %f", got)
	}
	if got := Cosine(Embed("AnalyzeRepo"), Embed("analyzerepo")); got <= 0 {
		t.Fatalf("whole identifier is not embedded: %f", got)
	}
}

func TestEmbedIndexBoundsHighBitHash(t *testing.T) {
	// Ensure we exercise single-token lowercase words whose FNV-32a Sum32 has
	// bit 31 set (>= 0x80000000), which used to go negative under 32-bit signed
	// int(h.Sum32())%Dim.
	testedHighBit := 0
	for a := 'a'; a <= 'z'; a++ {
		for b := 'a'; b <= 'j'; b++ {
			word := "word" + string([]rune{a, b})
			h := fnv.New32a()
			h.Write([]byte(word))
			sum := h.Sum32()
			if sum >= 0x80000000 {
				testedHighBit++
			}
			wantIdx := int(sum % uint32(Dim))
			if wantIdx < 0 || wantIdx >= Dim {
				t.Fatalf("bucket out of range: %d", wantIdx)
			}
			v := Embed(word)
			if len(v) != Dim {
				t.Fatalf("len(Embed(%q)) = %d, want %d", word, len(v), Dim)
			}
			// Lowercase alphabetic word does not split, activating only wantIdx.
			if math.Abs(float64(v[wantIdx])-1.0) > 1e-5 {
				t.Fatalf("Embed(%q)[%d] = %v, want 1.0", word, wantIdx, v[wantIdx])
			}
		}
	}
	if testedHighBit == 0 {
		t.Fatal("test fixture did not cover any high-bit FNV-32a hashes")
	}
}
