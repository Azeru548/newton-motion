package domain

import (
	"strings"
	"testing"
)

func validBrief() CreativeBrief {
	return CreativeBrief{
		SchemaVersion: BriefSchemaVersion,
		Product:       "Newton", Audience: "motion designers",
		Objective: "launch", KeyMessage: "Reference-driven motion design",
		DurationMS: 3000, Format: Aspect16x9,
		VisualPreferences: []string{"editorial", "high contrast"},
		Constraints:       []string{"no price on screen"},
		Assets:            []BriefAsset{{ID: "logo", Kind: AssetLogo, Label: "Newton mark"}},
	}
}

func validGraph() SceneGraph {
	return SceneGraph{
		SchemaVersion: SceneGraphSchemaVersion,
		Assets:        []Asset{{ID: "logo", Kind: AssetLogo, Label: "Newton mark"}},
		Scenes: []Scene{
			{
				ID: "establish", Intent: BeatEstablish, Summary: "Open on the mark", DurationMS: 1600,
				Background: "bg",
				Layers: []Layer{
					{ID: "title", Kind: LayerText, Box: Box{X: 0.1, Y: 0.2, W: 0.8, H: 0.2}, Z: 1, Opacity: 1,
						Text: &TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 96, Align: "left"}},
				},
				Motion: []MotionSpec{{Primitive: "opacity", TargetLayerID: "title",
					Params: map[string]any{"from": 0.0, "to": 1.0}, StartMS: 0, EndMS: 400,
					Easing: Easing{Type: EasingCubic, P: [4]float64{0.22, 1, 0.36, 1}}}},
			},
			{
				ID: "close", Intent: BeatClose, Summary: "Close on the logo", DurationMS: 1400,
				Background: "bg",
				Layers: []Layer{
					{ID: "mark", Kind: LayerImage, AssetID: "logo",
						Box: Box{X: 0.3, Y: 0.3, W: 0.4, H: 0.4}, Z: 1, Opacity: 1},
				},
			},
		},
		Transitions: []SceneTransition{{FromSceneID: "establish", ToSceneID: "close",
			Kind: "fade", DurationMS: 200}},
	}
}

func TestCreativeBriefValidationAndHash(t *testing.T) {
	brief := validBrief()
	if err := brief.Validate(); err != nil {
		t.Fatalf("valid brief: %v", err)
	}
	hash, err := brief.BriefHash()
	if err != nil || len(hash) != 64 {
		t.Fatalf("brief hash = %q, %v", hash, err)
	}
	again, _ := brief.BriefHash()
	if hash != again {
		t.Fatal("brief hash is not deterministic")
	}
	brief.KeyMessage = ""
	if err := brief.Validate(); err == nil {
		t.Fatal("empty key message accepted")
	}
	brief = validBrief()
	brief.DurationMS = 0
	if err := brief.Validate(); err == nil {
		t.Fatal("zero duration accepted")
	}
	brief = validBrief()
	brief.Format = "4:3"
	if err := brief.Validate(); err == nil {
		t.Fatal("unsupported format accepted")
	}
	brief = validBrief()
	brief.Assets = append(brief.Assets, brief.Assets[0])
	if err := brief.Validate(); err == nil {
		t.Fatal("duplicate asset accepted")
	}
}

func TestSceneGraphValidationAndTimeline(t *testing.T) {
	graph := validGraph()
	if err := graph.Validate(Rate{Num: 30, Den: 1}, 3000); err != nil {
		t.Fatalf("valid graph: %v", err)
	}
	if got := graph.TotalDuration(); got != 3000 {
		t.Fatalf("total duration = %d, want 3000", got)
	}
	hash, err := graph.GraphHash()
	if err != nil || len(hash) != 64 {
		t.Fatalf("graph hash = %q, %v", hash, err)
	}
	again, _ := graph.GraphHash()
	if again != hash {
		t.Fatal("graph hash is not deterministic")
	}

	graph.Scenes[1].DurationMS = 1000
	if err := graph.Validate(Rate{Num: 30, Den: 1}, 3000); err == nil {
		t.Fatal("duration mismatch accepted")
	}
}

func TestSceneGraphRejectsInvalidReferencesAndBounds(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*SceneGraph)
	}{
		{"undeclared asset", func(g *SceneGraph) { g.Scenes[1].Layers[0].AssetID = "missing" }},
		{"duplicate layer", func(g *SceneGraph) { g.Scenes[1].Layers[0].ID = "title" }},
		{"unknown motion target", func(g *SceneGraph) { g.Scenes[0].Motion[0].TargetLayerID = "missing" }},
		{"motion outside scene", func(g *SceneGraph) { g.Scenes[0].Motion[0].EndMS = 2000 }},
		{"non adjacent transition", func(g *SceneGraph) {
			g.Transitions[0].ToSceneID = "establish"
		}},
		{"box outside frame", func(g *SceneGraph) { g.Scenes[0].Layers[0].Box.X = 0.95 }},
		{"missing text", func(g *SceneGraph) { g.Scenes[0].Layers[0].Text = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			graph := validGraph()
			tc.mutate(&graph)
			if err := graph.Validate(Rate{Num: 30, Den: 1}, 3000); err == nil {
				t.Fatalf("%s accepted", tc.name)
			}
		})
	}
}

func TestDirectionProposalRequiresEvidenceAndAreas(t *testing.T) {
	proposal := DirectionProposal{
		Name: "Editorial", Thesis: "Product as sculpture.",
		VisualLanguage: []string{"high contrast", "single accent"},
		Pacing:         DirectionPacing{Character: "decisive", CutsPerTenSeconds: 4, CutOnBeat: true},
		Transitions:    []TransitionChoice{{Kind: "cut", Use: "between proof beats"}},
		Typography:     DirectionTypography{Strategy: "one display line", DisplayRole: "display", BodyRole: "body"},
		Composition:    DirectionComposition{Strategy: "centred", Grid: "12", NegativeSpace: "generous"},
		Narrative: []NarrativeBeat{
			{Intent: BeatEstablish, Summary: "Set the stage", Share: 0.4},
			{Intent: BeatClose, Summary: "Close", Share: 0.6},
		},
	}
	for _, area := range []string{"visual_language", "pacing", "transitions", "typography", "composition", "narrative"} {
		proposal.Decisions = append(proposal.Decisions, ProposedDecision{
			Area: area, Choice: area, Rationale: "because", Primitives: []string{"set_transform"},
		})
	}
	if err := proposal.ValidateProposal(); err != nil {
		t.Fatalf("valid proposal: %v", err)
	}
	proposal.Decisions = proposal.Decisions[:5]
	if err := proposal.ValidateProposal(); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing area error = %v", err)
	}
}

func TestStoryboardHashAndApprovalValidation(t *testing.T) {
	graph := validGraph()
	hash, _ := graph.GraphHash()
	storyboard := Storyboard{
		SchemaVersion: StoryboardSchemaVersion,
		ID:            NewStoryboardID(), ProjectID: NewProjectID(), Revision: 1,
		DirectionID: NewDirectionID(), BriefHash: strings.Repeat("a", 64),
		Graph: graph, ContentHash: hash, Status: StoryboardDraft,
		Generator: "test", CreatedAt: 1,
	}
	if err := storyboard.Validate(); err != nil {
		t.Fatalf("valid storyboard: %v", err)
	}
	storyboard.Graph.Scenes[0].Summary = "changed"
	if err := storyboard.Validate(); err == nil {
		t.Fatal("storyboard accepted a graph that no longer matches its hash")
	}
	approval := Approval{StoryboardID: storyboard.ID, ContentHash: strings.Repeat("b", 64),
		Actor: "human:test", Decision: ApprovalApproved}
	if err := approval.Validate(); err != nil {
		t.Fatalf("valid approval: %v", err)
	}
	approval.Actor = ""
	if err := approval.Validate(); err == nil {
		t.Fatal("approval without actor accepted")
	}
}
