# Draft ADRs (docs/adr/draft/<ID>.md) and their references.
package adr_test

import rego.v1

d1 := "20261129T162530Z-a3f9c21e"

d2 := "20261129T170000Z-0b1c4d5e"

test_draft_clean if {
	count(deny_of([draft_doc(d1, "Accepted")])) == 0
}

test_draft_clean_with_numbered if {
	count(deny_of([valid(1, "Accepted"), valid(2, "Accepted"), draft_doc(d1, "Accepted"), draft_doc(d2, "Rejected")])) == 0
}

# file-name

test_draft_bad_names if {
	bad := ["a3f9c21e.md", "20261129T162530Z-A3F9C21E.md", "20261129T162530Z-a3f.md", "20261129T162530Z-a3f9c.md", "20261129T162530Z-a3f9c2.md", "20261129T162530Z-a3f9c21.md", "20261129T162530Z-a3f9c21ef.md", "20261129T162530-a3f9c21e.md", "20261129T162530Z-a3f9c21e.markdown", "001.md", "20261129T162530Z-a3f9c21e-title.md"]
	every name in bad {
		["file-name", $"docs/adr/draft/{name}", 1] in hits([object.union(draft_doc(d1, "Accepted"), {"name": name, "path": $"docs/adr/draft/{name}"})])
	}
}

# The draft that was written with 4 digits (ADR-20261129T073402Z-8243) keeps its ID.
test_draft_four_digit_id_is_accepted if {
	id := "20261129T073402Z-8243"
	count(deny_of([draft_doc(id, "Accepted")])) == 0
	count(deny_of([valid(1, $"Accepted\nPartly replaced by ADR-{id}"), draft_doc(id, "Accepted")])) == 0
}

test_draft_name_is_not_a_number if {
	doc := object.union(valid(1, "Accepted"), {"path": "docs/adr/draft/001.md"})
	"file-name" in rules_of([doc])
}

test_numbered_name_is_not_an_id if {
	doc := object.union(draft_doc(d1, "Accepted"), {"path": $"docs/adr/{d1}.md"})
	"file-name" in rules_of([doc])
}

# title

test_draft_h1_must_match_id if {
	doc := object.union(draft_doc(d1, "Accepted"), {"blocks": draft_blocks(d2, "Accepted")})
	hits([doc]) == {["title", path_of_draft(d1), 1]}
	messages_of([doc], "title") == {$"the H1 must be \"ADR-{d1}: Title\""}
}

test_draft_h1_with_a_number_is_wrong if {
	doc := object.union(draft_doc(d1, "Accepted"), {"blocks": adr_blocks(1, "Accepted")})
	"title" in rules_of([doc])
}

test_numbered_h1_with_an_id_is_wrong if {
	doc := object.union(valid(1, "Accepted"), {"blocks": draft_blocks(d1, "Accepted")})
	"title" in rules_of([doc])
}

path_of_draft(id) := $"docs/adr/draft/{id}.md"

# the same sections and status rules

test_draft_sections_and_status if {
	blocks := [b | some b in draft_blocks(d1, "Accepted"); b.text != "Context"]
	messages_of([object.union(draft_doc(d1, "Accepted"), {"blocks": blocks})], "required-sections") == {"missing \"## Context\""}
	"status-value" in rules_of([draft_doc(d1, "Pending")])
	"status-lines" in rules_of([draft_doc(d1, "Accepted\nSee also ADR-001")])
}

# duplicate-id

test_draft_duplicate_id if {
	docs := [
		draft_doc(d1, "Accepted"),
		object.union(draft_doc(d1, "Accepted"), {"path": $"docs/adr/draft/other/{d1}.md"}),
	]
	hits(docs) == {["duplicate-id", path_of_draft(d1), 1], ["duplicate-id", $"docs/adr/draft/other/{d1}.md", 1]}
	messages_of(docs, "duplicate-id") == {$"draft ID {d1} is used by more than one file"}
}

test_draft_distinct_ids if {
	not "duplicate-id" in rules_of([draft_doc(d1, "Accepted"), draft_doc(d2, "Accepted")])
}

# number-sequence and duplicate-number are for numbered ADRs

test_drafts_do_not_take_part_in_the_sequence if {
	docs := [valid(1, "Accepted"), valid(2, "Accepted"), draft_doc(d1, "Accepted"), draft_doc(d2, "Accepted")]
	not "number-sequence" in rules_of(docs)
	not "duplicate-number" in rules_of(docs)
}

test_drafts_alone_have_no_sequence if {
	count(deny_of([draft_doc(d1, "Accepted")])) == 0
}

test_gap_in_numbers_still_reported_with_drafts if {
	docs := [valid(1, "Accepted"), valid(3, "Accepted"), draft_doc(d1, "Accepted")]
	hits(docs) == {["number-sequence", path_of(3), 1]}
}

# references

test_numbered_refers_to_draft if {
	docs := [valid(1, $"Accepted\nPartly replaced by ADR-{d1}."), draft_doc(d1, "Accepted")]
	count(deny_of(docs)) == 0
}

test_numbered_superseded_by_draft if {
	count(deny_of([valid(1, $"Superseded by ADR-{d1}"), draft_doc(d1, "Accepted")])) == 0
}

test_draft_refers_to_later_draft if {
	count(deny_of([draft_doc(d1, $"Accepted\nPartly replaced by ADR-{d2}"), draft_doc(d2, "Accepted")])) == 0
}

test_draft_refers_to_earlier_draft if {
	docs := [draft_doc(d1, "Accepted"), draft_doc(d2, $"Accepted\nPartly replaced by ADR-{d1}")]
	hits(docs) == {["reference-direction", path_of_draft(d2), 6]}
	messages_of(docs, "reference-direction") == {$"Partly replaced by ADR-{d1} must point to a later ADR"}
}

test_draft_refers_to_itself if {
	"reference-direction" in rules_of([draft_doc(d1, $"Superseded by ADR-{d1}")])
}

# A draft is numbered after every numbered ADR, so pointing at a numbered ADR
# from a draft points back.
test_draft_refers_to_numbered if {
	docs := [valid(1, "Accepted"), draft_doc(d1, "Accepted\nPartly replaced by ADR-001")]
	hits(docs) == {["reference-direction", path_of_draft(d1), 6]}
}

test_reference_to_missing_draft if {
	docs := [valid(1, $"Accepted\nPartly replaced by ADR-{d1}")]
	hits(docs) == {["reference-target", path_of(1), 6]}
	messages_of(docs, "reference-target") == {$"Partly replaced by ADR-{d1}, which does not exist"}
}

test_reference_to_missing_numbered_from_draft if {
	messages_of([draft_doc(d1, "Superseded by ADR-009")], "reference-target") == {"Superseded by ADR-009, which does not exist"}
}

test_replacement_cycle_through_drafts if {
	docs := [draft_doc(d1, $"Superseded by ADR-{d2}"), draft_doc(d2, $"Superseded by ADR-{d1}")]
	"replacement-cycle" in rules_of(docs)
}

test_no_cycle_in_a_chain if {
	docs := [valid(1, $"Superseded by ADR-{d1}"), draft_doc(d1, $"Superseded by ADR-{d2}"), draft_doc(d2, "Accepted")]
	not "replacement-cycle" in rules_of(docs)
}

# status

test_status_accepts_draft_ids if {
	docs := [
		draft_doc(d1, $"Superseded by ADR-{d2}."),
		draft_doc(d2, $"Accepted\nPartly replaced by ADR-20261130T000000Z-ffffffff"),
		draft_doc("20261130T000000Z-ffffffff", "Accepted"),
	]
	count(deny_of(docs)) == 0
}

test_status_rejects_bad_ids if {
	"status-value" in rules_of([draft_doc(d1, "Superseded by ADR-20261129T170000Z-0B1C4D5E")])
	"status-lines" in rules_of([draft_doc(d1, "Accepted\nPartly replaced by ADR-2026")])
}

test_reference_placement_with_draft_id if {
	doc := object.union(draft_doc(d1, "Accepted"), {"blocks": array.flatten([
		array.slice(draft_blocks(d1, "Accepted"), 0, 3),
		[block("paragraph", 7, $"Partly replaced by ADR-{d2}")],
		array.slice(draft_blocks(d1, "Accepted"), 3, 9),
	])})
	"reference-placement" in rules_of([doc, draft_doc(d2, "Accepted")])
}

# links

test_link_to_draft if {
	doc := object.union(valid(1, "Accepted"), {"links": [link(23, $"./draft/{d1}.md", $"docs/adr/draft/{d1}.md", "file")]})
	count(deny_of([doc, draft_doc(d1, "Accepted")])) == 0
}

test_broken_link_in_draft if {
	doc := object.union(draft_doc(d1, "Accepted"), {"links": [link(27, "../gone.md", "docs/adr/gone.md", "missing")]})
	hits([doc]) == {["broken-link", path_of_draft(d1), 27]}
}

test_draft_not_accepted_links_are_free if {
	doc := object.union(draft_doc(d1, "Rejected"), {"links": [link(27, "../gone.md", "docs/adr/gone.md", "missing")]})
	count(deny_of([doc])) == 0
}
