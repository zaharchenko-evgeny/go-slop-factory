---
name: accio
description: "Code search for a repository with the accio CLI. Use whenever you would run grep, rg, Grep, Glob or find over source code, and before changing code you have not read. Not needed for reading a named file, logs, builds, tests or a diff."
---

# Accio

Pick by what you hold:

- **A name from the task** (class, function, member): `accio symbol Name --source-lines` prints the declaration with its body (a long function's first 30 lines; `all` for the whole); several at once: `accio symbol A B --source-lines`. A short file comes whole; otherwise the body names the file's imports and the same-file declarations it uses.
- **Text the code contains**: `accio locate 'text' --scope dir/`; a small answer shows the lines around each hit; several texts in one call: `accio locate 'a' 'b'`. Alternatives: `accio locate 'a|b' --mode regex`, never `a\|b`.
- **A file name you know only in part**: `accio files 'Service*'`; quote globs. A file whose path you know needs no lookup: `accio locate 'text' --scope path/File.kt` shows its lines around each hit.
- **A behaviour, with no name, text or path to go on**: `accio locate 'how does X happen' --mode semantic`, a full question; ranked leads, inspect the relevant one and stop. To plan an edit at a known place: `accio context 'change X' --scope dir/`.
- **Changing or deleting a declaration**: `accio references Name` for every use, labelled; `accio implementations Type` for subtypes. Structural leads, not compiler proofs.

An answer is bounded: read it whole, never through `head`. Trust an `exact` or `structural`, `complete` answer and stop; narrow with `--scope` rather than a second search. `heuristic` or `unknown`: a ranked lead, not an answer. `partial`: narrow `--scope` or raise `--limit`. `match=similar`: the name matched ignoring case. At zero hits or `unavailable` the note says where the words are; its suggestions are not matches. An error is not evidence of absence.

The rest: `accio trace Name` and `accio impact Name` walk the call graph, `accio tests Name` the tests that reach it, `accio unused --scope dir/` lists dead-code candidates; `accio <command> --help` has every flag. `--scope` takes directories, quoted globs (`'*.kt'`, `'!**/generated/**'`) or files, repeatable; `--no-tests` drops tests; `--project <dir>` a dependency's sources, git or not; `--format json` for parsing.
