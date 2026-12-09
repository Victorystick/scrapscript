package eval

import "testing"

// WithoutOptimisation turns optimisation off for new environments, until
// the function it returns is called.
func WithoutOptimisation() (restore func()) {
	optimise = false
	return func() { optimise = true }
}

// TestWithoutOptimisation runs the tests that evaluate programs again with
// optimisation off, so that the results and errors of every program are
// compared both ways: optimisation must not change them.
func TestWithoutOptimisation(t *testing.T) {
	defer WithoutOptimisation()()
	for _, test := range []struct {
		name string
		f    func(*testing.T)
	}{
		{"Eval", TestEval},
		{"EvalString", TestEvalString},
		{"TailCalls", TestTailCalls},
		{"ExpressionFragments", TestExpressionFragments},
		{"ExpressionAlgebras", TestExpressionAlgebras},
		{"Failures", TestFailures},
		{"EvalImport", TestEvalImport},
		{"DestructureImport", TestDestructureImport},
		{"ImportType", TestImportType},
		{"ImportTypeMember", TestImportTypeMember},
		{"ScrapItentity", TestScrapItentity},
		{"PathImports", TestPathImports},
		{"ScrapsAreBoundOnce", TestScrapsAreBoundOnce},
		{"ErrorsInScrapsReferredTo", TestErrorsInScrapsReferredTo},
		{"ReadDraft", TestReadDraft},
		{"Apply", TestApply},
		{"Printed", TestPrinted},
		{"PrintedMembers", TestPrintedMembers},
		{"PrintedImports", TestPrintedImports},
		{"RoundTrip", TestRoundTrip},
		{"VariantPayloads", TestVariantPayloads},
	} {
		t.Run(test.name, test.f)
	}
}
