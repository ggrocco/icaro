package workflow

import "context"

type triggerKey struct{}

// WithTrigger carries a run's trigger payload to an ActionExecutor, which
// may read provider identifiers from it: a GitHub App auth mints for the
// delivery's trigger.installation_id instead of looking it up (ADR 0041).
// The payload is not an input; the executor validates what it reads.
func WithTrigger(ctx context.Context, trigger map[string]any) context.Context {
	if trigger == nil {
		return ctx
	}
	return context.WithValue(ctx, triggerKey{}, trigger)
}

// TriggerOf returns the trigger payload WithTrigger attached, or nil.
func TriggerOf(ctx context.Context) map[string]any {
	t, _ := ctx.Value(triggerKey{}).(map[string]any)
	return t
}
