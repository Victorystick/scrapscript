package eval_test

import (
	"testing"

	"github.com/Victorystick/scrapscript/eval"
)

// TestWithoutOptimisation runs the tests of this package that evaluate
// programs again with optimisation off, as eval's own do.
func TestWithoutOptimisation(t *testing.T) {
	defer eval.WithoutOptimisation()()
	for _, test := range []struct {
		name string
		f    func(*testing.T)
	}{
		{"Check", TestCheck},
		{"RunProgram", TestRunProgram},
		{"HostFunc", TestHostFunc},
		{"Shape", TestShape},
		{"ShapeField", TestShapeField},
		{"CallFailure", TestCallFailure},
		{"Same", TestSame},
		{"Depth", TestDepth},
		{"DepthCall", TestDepthCall},
		{"Test", TestTest},
	} {
		t.Run(test.name, test.f)
	}
}
