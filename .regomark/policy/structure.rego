# File names, the H1 and the required sections.
package adr

import rego.v1

import data.adrlib

required := ["Status", "Context", "Decision", "Consequences"]

order[name] := i if some i, name in required

deny contains {"rule": "file-name", "path": doc.path, "line": 1, "message": msg} if {
	msg := "the file name must be NNN.md"
	some doc in input.documents
	not adrlib.draft(doc)
	not regex.match(`^\d{3}\.md$`, doc.name)
}

deny contains {"rule": "file-name", "path": doc.path, "line": 1, "message": msg} if {
	msg := "the file name of a draft must be <ID>.md, with an ID like 20261129T162530Z-a3f9c21e"
	some doc in input.documents
	adrlib.draft(doc)
	not adrlib.draft_id(doc)
}

deny contains {"rule": "title", "path": doc.path, "line": 1, "message": msg} if {
	some doc in input.documents
	n := count(adrlib.headings(doc, 1))
	n != 1
	msg := $"an ADR has exactly one H1, found {n}"
}

deny contains {"rule": "title", "path": doc.path, "line": h.line, "message": msg} if {
	some doc in input.documents
	some h in adrlib.headings(doc, 1)
	not regex.match(sprintf(`^ADR-%s: \S`, [adrlib.key(doc)]), h.text)
	msg := sprintf("the H1 must be \"ADR-%s: Title\"", [adrlib.key(doc)])
}

deny contains {"rule": "required-sections", "path": doc.path, "line": 1, "message": msg} if {
	some doc in input.documents
	some name in required
	not name in adrlib.h2_names(doc)
	msg := $"missing \"## {name}\""
}

deny contains {"rule": "section-order", "path": doc.path, "line": b.line, "message": msg} if {
	some doc in input.documents
	present := [h | some h in adrlib.headings(doc, 2); h.text in required]
	some k in numbers.range(1, count(present) - 1)
	a := present[k - 1]
	b := present[k]
	order[a.text] > order[b.text]
	msg := $"\"## {b.text}\" must come before \"## {a.text}\""
}
