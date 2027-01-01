package tasks

import "context"

// Actor kinds.
const (
	// ActorOperator is the person who holds the daemon's own operator token.
	ActorOperator = "operator"
	// ActorToken is an external agent with a scoped token; Name is the token's.
	ActorToken = "token"
	// ActorAgent is an agent step; Name is the task it runs for.
	ActorAgent = "agent"
	// ActorWorkflow is a step of a workflow that the operator let act without asking.
	ActorWorkflow = "workflow"
	// ActorAuto is the daemon deciding by its configured rules.
	ActorAuto = "auto"
)

// Actor says who caused an audit event. The zero value means nobody asked for
// it: the daemon moved its own work along.
type Actor struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

type actorKey struct{}

// WithActor returns a context whose audit events the store attributes to a.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the actor that WithActor set, or the zero Actor.
func ActorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(actorKey{}).(Actor)
	return a
}
