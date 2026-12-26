package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// tokenCommand manages the scoped tokens of external agents. Creating one
// prints the path of its file, never the secret.
func tokenCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.ListTokens(ctx))
	case len(args) == 2 && args[0] == "revoke":
		return answer(ctx)(c.RevokeToken(ctx, args[1]))
	case len(args) < 2 || args[0] != "create" || strings.HasPrefix(args[1], "-"):
		return usage(Usage("token"))
	}
	flags := flag.NewFlagSet("token create", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	expires := flags.Duration("expires", 0, "how long the token lives")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 {
		return usage(Usage("token"))
	}
	req := client.CreateTokenRequest{Name: args[1]}
	flags.Visit(func(*flag.Flag) { req.ExpiresIn = expires.String() })
	token, err := c.CreateToken(ctx, req)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, token.Path)
	return err
}
