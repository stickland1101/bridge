package kernel

import "github.com/stickland1101/bridge/internal/workflowtpl"

// Production caller for the declarative red-green-blue template
// (reuse-1): kernel state transitions sign colors and advance runs
// through the embedded workflow.yaml definition instead of trusting
// an executor's claimed color. The template is parsed and validated
// once; a bad template fails closed on every call.
var workflowDef, workflowErr = func() (workflowtpl.Definition, error) {
	d, err := workflowtpl.Parse(workflowtpl.TemplateYAML)
	if err != nil {
		return workflowtpl.Definition{}, err
	}
	return d, workflowtpl.ValidateGraph(d)
}()

// withWorkflow is the single fail-closed gate for template callers.
func withWorkflow[T any](fn func(workflowtpl.Definition) (T, error)) (T, error) {
	var zero T
	if workflowErr != nil {
		return zero, workflowErr
	}
	return fn(workflowDef)
}

// SignWorkflowColor machine-issues the color for a workflow step;
// claimed is the executor's self-report and never signs.
func SignWorkflowColor(step, claimed string) (string, error) {
	return withWorkflow(func(d workflowtpl.Definition) (string, error) {
		return workflowtpl.SignColor(d, step, claimed)
	})
}

// AdvanceWorkflow applies one verdict to a red-green-blue run at the
// given step/round through the template state machine (bounded
// rounds, three terminal outcomes, no fourth state).
func AdvanceWorkflow(step string, round int, verdict string) (workflowtpl.Run, error) {
	return withWorkflow(func(d workflowtpl.Definition) (workflowtpl.Run, error) {
		return workflowtpl.Advance(d, workflowtpl.Run{Step: step, Round: round}, verdict)
	})
}
