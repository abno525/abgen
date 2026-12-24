## How it's set up

Papers in LaTeX, notes in Markdown. The preview shows the document that changed last, or the one chosen there. It typesets LaTeX again by itself whenever a file changes, and shows the error if that fails.

| File | What it is |
|---|---|
| `paper.tex` | A paper. Each `.tex` file here with a `\documentclass` becomes a PDF of its own. |
| `notes.md` | Notes. Any other `.md` file works too. |
| `.latexmkrc` | How `latexmk` makes the PDFs: with pdfLaTeX, into `pdf/`. |

- `latexmk` in this folder makes all PDFs. They aren't in git, because they can be made again.
- Rename `paper.tex` to what it is about. Delete what the project doesn't need: a paper needs no notes, and notes need no paper.
- The class and packages in `paper.tex` are only a start: choose what fits a letter, a CV, slides or a thesis. If it needs a font of the system, set `$pdf_mode = 4` in `.latexmkrc` for LuaLaTeX.
- For sources, add `references.bib`. PDFs that the owner collects go in `sources/`; `pdftotext` reads them.
- `pandoc` turns a note into a PDF or a Word file.
- **Never make up a source, a quote or a number.** Ask, or mark the place as open. What it says is the owner's decision.
