# The policies in this directory are taken from babarot/claude-recall
# (https://github.com/babarot/claude-recall/tree/main/.regomark/policy),
# under the MIT License in ../LICENSE.

# METADATA
# title: ADR policies
# description: regomark collects deny from this package (entrypoint adr).
# entrypoint: true
package adr

import rego.v1

schema_version := 3

rule_ids := {
	"file-name",
	"title",
	"required-sections",
	"section-order",
	"status-paragraph",
	"status-value",
	"status-lines",
	"reference-placement",
	"reference-target",
	"reference-direction",
	"duplicate-number",
	"duplicate-id",
	"number-sequence",
	"renumbered-reference",
	"replacement-cycle",
	"broken-link",
	"spec-detail",
	"procedure",
}
