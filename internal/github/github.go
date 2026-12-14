// Package github holds the GitHub reads that only the dispatcher and cage
// review use. The gate's own reads (the pull request it decides on,
// its input, the check runs, the cage/gate check) stay in internal/gate, so a
// change here cannot change what the gate decides: internal/gate never imports
// this package (internal/archtest checks it).
package github

import "github.com/yagihash/cage/internal/gate"

// Client reads GitHub for the dispatcher, through the gate's client (the same
// token, cache and rate limit). It also has the gate's own methods, which are
// the gate's client's, until the rest of the reads that only others use move
// here.
type Client struct {
	*gate.GitHub
	// CIWorkflow is the workflow that makes the CI check, gate.ci_workflow
	// (a glob, matched as gate.CIWorkflowGlob does): CI reads whether its
	// runs on a head are still queued or in progress. Empty reads none.
	CIWorkflow string
}

// New returns a Client on g.
func New(g *gate.GitHub) *Client { return &Client{GitHub: g} }

// pull is the part of a pull request that these reads use.
type pull struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"html_url"`
	Draft  bool   `json:"draft"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
}
