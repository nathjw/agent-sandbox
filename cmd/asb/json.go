package main

import (
	"encoding/json"
	"fmt"

	"asb/internal/cli"
	"asb/internal/contract"

	"github.com/spf13/cobra"
)

// Reserve stdout before the config check, including auto-pull and debug output.
// Human progress and diagnostics remain available on stderr.
func beginJSON(cmd *cobra.Command) {
	c := env.Console
	c.JSON = &cli.JSONOutput{Writer: cmd.OutOrStdout()}
	c.Out = c.Err
	c.NoColor = true
}

func jsonMode() bool { return env != nil && env.Console != nil && env.Console.JSON != nil }

func respond(value any) {
	c := env.Console
	out := c.Out
	if c.JSON != nil {
		out = c.JSON.Writer
		// Gateway log records precede a final completion or failure response.
		_, event := value.(contract.GatewayLogResponse)
		c.JSON.Sent = !event
	}
	encoder := json.NewEncoder(out)
	switch value.(type) {
	case contract.GatewayLogResponse, contract.FailureResponse, contract.CompletionResponse:
	default:
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		c.WriteError("write response: %v", err)
		if c.JSON != nil {
			c.JSON.Err = err
		}
	}
}

func finishJSON(code int) int {
	if !jsonMode() {
		return code
	}
	c := env.Console
	if !c.JSON.Sent {
		if code == cli.ExitOK {
			respond(contract.CompletionResponse{OK: true})
		} else {
			message := c.JSON.LastError
			if message == "" {
				message = fmt.Sprintf("asb exited with code %d", code)
			}
			respond(contract.FailureResponse{Code: "failed", Message: message})
		}
	}
	if c.JSON.Err != nil {
		return cli.ExitFailure
	}
	return code
}
