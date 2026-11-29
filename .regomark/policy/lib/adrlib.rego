# Helpers for the ADR policies: headings, sections, the Status paragraph and
# the references in it.
package adrlib

import rego.v1

# The headings of a level, with their index in blocks.
headings(doc, level) := [{"i": i, "text": b.text, "line": b.line} |
	some i, b in doc.blocks
	b.kind == "heading"
	b.level == level
]

h2_names(doc) := {h.text | some h in headings(doc, 2)}

# The blocks of the H2 section named name, up to the next H1 or H2.
section(doc, name) := [b |
	some h in headings(doc, 2)
	h.text == name
	end := min({j | some j, x in doc.blocks; j > h.i; x.kind == "heading"; x.level <= 2} | {count(doc.blocks)})
	some j, b in doc.blocks
	j > h.i
	j < end
]

# The ID of a draft: YYYYMMDDTHHMMSSZ-xxxxxxxx, the UTC time of writing and 8
# lowercase hex digits. 4 digits are accepted too, for the one draft that
# was written with them. A draft lives in a draft/ directory and is numbered
# at a release.
id_pattern := `\d{8}T\d{6}Z-([0-9a-f]{8}|[0-9a-f]{4})`

# What follows "ADR-" in a reference: a number or a draft ID.
ref_id_pattern := concat("", ["(\\d{3}|", id_pattern, ")"])

draft(doc) if regex.match(`(^|/)draft/`, doc.path)

# The ID in the file name of a draft.
draft_id(doc) := m[0][1] if {
	draft(doc)
	m := regex.find_all_string_submatch_n(concat("", ["^(", id_pattern, ")\\.md$"]), doc.name, 1)
	count(m) == 1
}

# The number in the file name (1 for 001.md). A draft has none.
number(doc) := to_number(m[0][1]) if {
	not draft(doc)
	m := regex.find_all_string_submatch_n(`^(\d{3})\.md$`, doc.name, 1)
	count(m) == 1
}

# What "ADR-..." names: 001 for 001.md, the ID for a draft.
key(doc) := sprintf("%03d", [number(doc)])

key(doc) := draft_id(doc)

# Where an ADR comes in the order of the numbers. Drafts are numbered at a
# release, after every numbered ADR, in the order of their IDs.
rank(k) := [0, to_number(k)] if regex.match(`^\d{3}$`, k)

rank(k) := [1, k] if not regex.match(`^\d{3}$`, k)

# The first block under Status, when it is a paragraph.
status_paragraph(doc) := blocks[0] if {
	blocks := section(doc, "Status")
	count(blocks) > 0
	blocks[0].kind == "paragraph"
}

# The lines of the first paragraph under Status.
status_lines(doc) := [trim_space(l) | some l in split(status_paragraph(doc).text, "\n")]

status(doc) := status_lines(doc)[0]

accepted(doc) if status(doc) == "Accepted"

ref_pattern := concat("", ["^(Superseded by|Partly replaced by) ADR-(", ref_id_pattern, ")\\.?$"])

# The references in the first paragraph under Status, each on its own line.
refs(doc) := {{"kind": m[1], "target": m[2], "line": status_paragraph(doc).line + i} |
	some i, l in status_lines(doc)
	some m in regex.find_all_string_submatch_n(ref_pattern, l, 1)
}

# The draft IDs a numbered ADR was written under: the lines "Draft ID: <ID>"
# in its History section (tools/adrnumber writes them when it numbers a draft).
draft_ids_of(doc) := {m[1] |
	not draft(doc)
	some b in section(doc, "History")
	some m in regex.find_all_string_submatch_n(concat("", [`(?m)^Draft ID: (`, id_pattern, `)[ \t]*$`]), b.text, -1)
}

# The draft IDs a document names, as ADR-<ID> in the text or as a link to
# draft/<ID>.md, with the line of the mention.
mentioned_ids(doc) := {{"id": m[1], "line": b.line} |
	some b in doc.blocks
	some m in regex.find_all_string_submatch_n(concat("", [`ADR-(`, id_pattern, `)\b`]), b.text, -1)
} | {{"id": m[1], "line": l.line} |
	some l in doc.links
	some m in regex.find_all_string_submatch_n(concat("", [`draft/(`, id_pattern, `)\.md`]), l.dest, -1)
}
