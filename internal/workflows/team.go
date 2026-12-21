package workflows

// TeamMember describes one named member of the operator's team roster.
// Membership never grants permissions or tools.
type TeamMember struct {
	Name        string
	Profile     string
	Role        string
	Description string
	MaxParallel int
}
