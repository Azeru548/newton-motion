package domain

import "testing"

func TestQAProfileThresholdsAreValid(t *testing.T) {
	for _, profile := range []QAProfile{QAStandard, QAStrict, QARelaxed, QACustom} {
		if err := DefaultQAThresholds(profile).Validate(); err != nil {
			t.Fatalf("%s thresholds: %v", profile, err)
		}
	}
}

func TestQAStatusTransitions(t *testing.T) {
	if !QAPending.Transition(QAFailed) || !QAFailed.Transition(QARefined) ||
		!QARefined.Transition(QARevalidated) {
		t.Fatal("expected pending -> failed -> refined -> revalidated")
	}
	if QAPassed.Transition(QAPending) || QARefined.Transition(QAPassed) {
		t.Fatal("terminal or refined status moved backwards")
	}
}

func TestApplyRefinementIsTypedAndDoesNotMutateInput(t *testing.T) {
	graph := qaTestGraph()
	patch := qaTestPatch([]PatchOperation{{
		Op: PatchSceneDuration, SceneID: "scene_one", DurationMS: testInt64(1500),
	}, {
		Op: PatchLayerBox, SceneID: "scene_one", LayerID: "title",
		Box: &Box{X: 0.2, Y: 0.2, W: 0.6, H: 0.2},
	}})
	edited, affected, err := ApplyRefinement(graph, patch)
	if err != nil {
		t.Fatalf("ApplyRefinement: %v", err)
	}
	if len(affected) != 1 || affected[0] != "scene_one" {
		t.Fatalf("affected = %v", affected)
	}
	if edited.Scenes[0].DurationMS != 1500 || edited.Scenes[0].Layers[0].Box.X != 0.2 {
		t.Fatalf("edited graph = %+v", edited.Scenes[0])
	}
	if graph.Scenes[0].DurationMS != 1000 || graph.Scenes[0].Layers[0].Box.X != 0.1 {
		t.Fatal("ApplyRefinement mutated its input")
	}
}

func TestApplyRefinementRejectsUnknownSceneAndBadID(t *testing.T) {
	graph := qaTestGraph()
	patch := qaTestPatch([]PatchOperation{{
		Op: PatchSceneDuration, SceneID: "missing", DurationMS: testInt64(1500),
	}})
	if _, _, err := ApplyRefinement(graph, patch); CodeOf(err) != CodeValidation {
		t.Fatalf("unknown scene error = %v", err)
	}
	patch = qaTestPatch([]PatchOperation{{Op: "run_shell", SceneID: "scene_one"}})
	if _, _, err := ApplyRefinement(graph, patch); CodeOf(err) != CodeValidation {
		t.Fatalf("unknown op error = %v", err)
	}
}

func TestStructuralPatchClassification(t *testing.T) {
	if !PatchTextContent.Structural() || !PatchAsset.Structural() || !PatchSetTransition.Structural() {
		t.Fatal("content, asset and transition patches must invalidate approval")
	}
	for _, op := range []PatchOp{PatchSceneDuration, PatchLayerBox, PatchTextStyle, PatchMotionParam} {
		if op.Structural() {
			t.Fatalf("%s must preserve approval", op)
		}
	}
}

func testInt64(v int64) *int64 { return &v }

func qaTestGraph() SceneGraph {
	return SceneGraph{
		SchemaVersion: SceneGraphSchemaVersion,
		Scenes: []Scene{{
			ID: "scene_one", Intent: BeatEstablish, Summary: "one", DurationMS: 1000,
			Layers: []Layer{{
				ID: "title", Kind: LayerText, Box: Box{X: 0.1, Y: 0.1, W: 0.8, H: 0.2},
				Z: 1, Opacity: 1,
				Text: &TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 96, Align: "left"},
			}},
		}},
	}
}

func qaTestPatch(operations []PatchOperation) RefinementPatch {
	return RefinementPatch{
		SchemaVersion:    RefinementPatchSchemaVersion,
		ID:               NewRefinementID(),
		QAReportID:       NewQAReportID(),
		ProjectID:        ProjectID("prj_01hzzzzzzzzzzzzzzzzzzzzzzz"),
		BaseStoryboardID: NewStoryboardID(),
		BaseHash:         "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Rationale:        "deterministic qa finding",
		Operations:       operations,
		CreatedAt:        1,
	}
}
