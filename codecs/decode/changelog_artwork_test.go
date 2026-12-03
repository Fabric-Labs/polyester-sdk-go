package decode

import (
	"encoding/json"
	"testing"

	changelogv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/changelog/v1"
)

func ptr(s string) *string { return &s }

// A release post's banner artwork reads whole: its preset and seed, kept as
// published, and its scene document and pictures when set. A post without
// artwork reads none.
func TestChangelogPostSummaryReadsArtwork(t *testing.T) {
	document := `{"version":1,"name":"Vortex","layers":[{"seed":12345678901234567890}]}`
	summary := ChangelogPostSummaryFromProto(&changelogv1.PostSummary{
		Slug: "v0.94.3",
		Artwork: &changelogv1.PostArtwork{
			PresetId: "vortex", Seed: "4294967295", DocumentJson: ptr(document),
			ImageUrl: ptr("https://example.com/banner.png"), OgImageUrl: ptr("https://example.com/og.png"),
		},
	})
	art := summary.Artwork
	if art == nil || art.PresetID != "vortex" || art.Seed != "4294967295" {
		t.Fatalf("artwork = %+v", art)
	}
	if art.DocumentJSON == nil || *art.DocumentJSON != document || art.ImageURL == nil || *art.ImageURL != "https://example.com/banner.png" ||
		art.OgImageURL == nil || *art.OgImageURL != "https://example.com/og.png" {
		t.Fatalf("artwork = %+v", art)
	}
	seed, err := art.SeedUint32()
	if err != nil || seed != 4294967295 {
		t.Fatalf("SeedUint32() = %d, %v", seed, err)
	}
	doc, err := art.Document()
	if err != nil || string(doc) != document {
		t.Fatalf("Document() = %s, %v", doc, err)
	}

	page := ChangelogPostsPageFromProto(&changelogv1.ListPostsResponse{Posts: []*changelogv1.PostSummary{
		{Slug: "v0.94.3", Artwork: &changelogv1.PostArtwork{PresetId: "vortex", Seed: "42"}},
		{Slug: "2026-11-30"},
	}})
	first := page.Posts[0].Artwork
	if first == nil || first.PresetID != "vortex" || first.DocumentJSON != nil || first.ImageURL != nil || first.OgImageURL != nil {
		t.Fatalf("preset-only artwork = %+v", first)
	}
	if doc, err := first.Document(); err != nil || doc != nil {
		t.Fatalf("Document() of a preset-only artwork = %s, %v", doc, err)
	}
	if page.Posts[1].Artwork != nil {
		t.Fatalf("a post without artwork reads %+v", page.Posts[1].Artwork)
	}
	raw, _ := json.Marshal(page.Posts[1])
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	if _, ok := fields["artwork"]; ok {
		t.Fatalf("absent artwork is in the JSON: %s", raw)
	}
}

// The seed helper refuses a seed outside an unsigned 32-bit integer, and the
// document helper a document that is not JSON.
func TestChangelogArtworkHelpersRefuseMalformedValues(t *testing.T) {
	for _, seed := range []string{"", "4294967296", "-1", "abc", " 1"} {
		art := ChangelogPostSummaryFromProto(&changelogv1.PostSummary{Artwork: &changelogv1.PostArtwork{PresetId: "vortex", Seed: seed}}).Artwork
		if _, err := art.SeedUint32(); err == nil {
			t.Fatalf("seed %q parsed", seed)
		}
	}
	art := ChangelogPostSummaryFromProto(&changelogv1.PostSummary{Artwork: &changelogv1.PostArtwork{PresetId: "vortex", Seed: "1", DocumentJson: ptr("{not json")}}).Artwork
	if _, err := art.Document(); err == nil {
		t.Fatal("a malformed document parsed")
	}
}
