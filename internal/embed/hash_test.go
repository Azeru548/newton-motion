package embed

import (
	"context"
	"math"
	"testing"
)

func TestHashIsDeterministic(t *testing.T) {
	ctx := context.Background()
	first, err := NewHash(0).Embed(ctx, []string{"fast zoom push in", "static wide shot"})
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	second, err := NewHash(0).Embed(ctx, []string{"fast zoom push in", "static wide shot"})
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	for i := range first {
		for j := range first[i] {
			if first[i][j] != second[i][j] {
				t.Fatalf("vector %d differs at %d: %v vs %v", i, j, first[i][j], second[i][j])
			}
		}
	}
}

func TestHashVectorsAreNormalised(t *testing.T) {
	vectors, err := NewHash(0).Embed(context.Background(), []string{"pan left over a city"})
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	var sum float64
	for _, v := range vectors[0] {
		sum += float64(v) * float64(v)
	}
	if math.Abs(math.Sqrt(sum)-1) > 1e-5 {
		t.Fatalf("norm = %v, want 1", math.Sqrt(sum))
	}
}

func TestHashEmptyTextIsZeroVector(t *testing.T) {
	vectors, err := NewHash(0).Embed(context.Background(), []string{""})
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	if len(vectors) != 1 || len(vectors[0]) != DefaultDim {
		t.Fatalf("shape = %d x %d, want 1 x %d", len(vectors), len(vectors[0]), DefaultDim)
	}
	for _, v := range vectors[0] {
		if v != 0 {
			t.Fatalf("empty text produced a non-zero component %v", v)
		}
	}
}

func TestHashKeepsRelatedTextCloser(t *testing.T) {
	vectors, err := NewHash(0).Embed(context.Background(), []string{
		"zoom in on the product",
		"slow zoom into the hero",
		"static wide landscape",
	})
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	related := cosine(vectors[0], vectors[1])
	unrelated := cosine(vectors[0], vectors[2])
	if related <= unrelated {
		t.Fatalf("related similarity %v is not above unrelated %v", related, unrelated)
	}
}

func TestEmbedHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewHash(0).Embed(ctx, []string{"anything"}); err == nil {
		t.Fatal("Embed() succeeded with a canceled context")
	}
}

func cosine(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
