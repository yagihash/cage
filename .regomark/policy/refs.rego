# References between ADRs, and their numbers.
package adr

import rego.v1

import data.adrlib

numbered := [{"path": doc.path, "number": adrlib.number(doc)} | some doc in input.documents]

numbers_present contains d.number if some d in numbered

# What "ADR-..." can name: a number (as 001) or the ID of a draft.
keys_present contains adrlib.key(doc) if some doc in input.documents

drafts := [{"path": doc.path, "id": adrlib.draft_id(doc)} | some doc in input.documents]

# The replacement graph, keyed by path so that duplicate numbers do not
# make the object conflict.
replacement_graph[doc.path] := {d.path | some r in adrlib.refs(doc); some d in input.documents; adrlib.key(d) == r.target} if {
	some doc in input.documents
}

deny contains {"rule": "reference-target", "path": doc.path, "line": r.line, "message": msg} if {
	some doc in input.documents
	some r in adrlib.refs(doc)
	not r.target in keys_present
	msg := sprintf("%s ADR-%s, which does not exist", [r.kind, r.target])
}

deny contains {"rule": "reference-direction", "path": doc.path, "line": r.line, "message": msg} if {
	some doc in input.documents
	some r in adrlib.refs(doc)
	adrlib.rank(r.target) <= adrlib.rank(adrlib.key(doc))
	msg := sprintf("%s ADR-%s must point to a later ADR", [r.kind, r.target])
}

deny contains {"rule": "duplicate-number", "path": d.path, "line": 1, "message": msg} if {
	some d in numbered
	count([x | some x in numbered; x.number == d.number]) > 1
	msg := sprintf("ADR number %03d is used by more than one file", [d.number])
}

deny contains {"rule": "duplicate-id", "path": d.path, "line": 1, "message": msg} if {
	some d in drafts
	count([x | some x in drafts; x.id == d.id]) > 1
	msg := $"draft ID {d.id} is used by more than one file"
}

deny contains {"rule": "number-sequence", "path": d.path, "line": 1, "message": msg} if {
	count(numbers_present) > 0
	some n in numbers.range(1, max(numbers_present))
	not n in numbers_present
	next := min({x | some x in numbers_present; x > n})
	some d in numbered
	d.number == next
	msg := sprintf("ADR number %03d is missing; numbers run from 001 without gaps", [n])
}

deny contains {"rule": "number-sequence", "path": d.path, "line": 1, "message": msg} if {
	msg := "ADR number 000 is not used; numbers run from 001"
	some d in numbered
	d.number == 0
}

# Reported on each reference whose target leads back to this ADR.
deny contains {"rule": "replacement-cycle", "path": doc.path, "line": r.line, "message": msg} if {
	msg := "this ADR is in a cycle of replacements"
	some doc in input.documents
	some r in adrlib.refs(doc)
	some d in input.documents
	adrlib.key(d) == r.target
	doc.path in graph.reachable(replacement_graph, {d.path})
}

# The number a draft got, by the Draft ID line in the numbered ADR.
renumbered[id] := sprintf("%03d", [adrlib.number(doc)]) if {
	some doc in input.documents
	some id in adrlib.draft_ids_of(doc)
}

# A reference outside the repository (a pull request, a comment) may still
# name a draft by its ID after a release numbered it; so may an ADR or a link
# written before that. The Draft ID line says what the number is now.
deny contains {"rule": "renumbered-reference", "path": doc.path, "line": r.line, "message": msg} if {
	some doc in input.documents
	some r in adrlib.mentioned_ids(doc)
	not r.id in keys_present
	number := renumbered[r.id]
	msg := sprintf("ADR-%s is ADR-%s now", [r.id, number])
}
