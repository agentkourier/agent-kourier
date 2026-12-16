# Third-party notices

Agent Kourier's own code is under the Apache License 2.0, in `LICENSE`. The page that `agent-kourier ui` serves carries the files
below, which others wrote; they are embedded in the binary with the page, and are not fetched at build time or at run time. This
file lists the page's files only: the Go modules the binary is built from carry their own licences.

## Fonts

Inter (400, 600 and 700) and JetBrains Mono (400 and 600), the Latin subsets as the Fontsource packages publish them, are under the
SIL Open Font License, Version 1.1. Its text, with each font's copyright line, is in
`internal/authoring/web/assets/fonts/OFL.txt`, which the binary carries and the page serves at `/fonts/OFL.txt`.

| File | Package | Source | Bytes | SHA-256 |
|---|---|---|---|---|
| `internal/authoring/web/assets/fonts/inter-latin-400-normal.woff2` | `@fontsource/inter` 5.3.2 | https://cdn.jsdelivr.net/npm/@fontsource/inter@5.3.2/files/inter-latin-400-normal.woff2 | 23664 | `8909904ab6c872eb994093482a88a28eca2cd95912d7b6fecd72103b0dc07edc` |
| `internal/authoring/web/assets/fonts/inter-latin-600-normal.woff2` | `@fontsource/inter` 5.3.2 | https://cdn.jsdelivr.net/npm/@fontsource/inter@5.3.2/files/inter-latin-600-normal.woff2 | 24452 | `f9a06e79cd3a2a20951c0f0e28f66dd0e6d3fda73911d640a2125c8fcb78f21a` |
| `internal/authoring/web/assets/fonts/inter-latin-700-normal.woff2` | `@fontsource/inter` 5.3.2 | https://cdn.jsdelivr.net/npm/@fontsource/inter@5.3.2/files/inter-latin-700-normal.woff2 | 24356 | `6f56409fd3d64bb85f7d070bce20749db2d66b6d63cec586cc22d1c761be2491` |
| `internal/authoring/web/assets/fonts/jetbrains-mono-latin-400-normal.woff2` | `@fontsource/jetbrains-mono` 5.3.1 | https://cdn.jsdelivr.net/npm/@fontsource/jetbrains-mono@5.3.1/files/jetbrains-mono-latin-400-normal.woff2 | 21168 | `14425ba9c695763c1547f48a206b7aa60350a33ae23de09f0407877f3fcd89eb` |
| `internal/authoring/web/assets/fonts/jetbrains-mono-latin-600-normal.woff2` | `@fontsource/jetbrains-mono` 5.3.1 | https://cdn.jsdelivr.net/npm/@fontsource/jetbrains-mono@5.3.1/files/jetbrains-mono-latin-600-normal.woff2 | 21860 | `400c6bfda18d5d14acad1c15d6dcb9f8e13c015e7286317e0b9a482539bef147` |

## Icons

Material Design Icons, by Pictogrammers, under the Pictogrammers Free License: the icons are under the Apache License 2.0 (its text
is in `LICENSE`), or under their own licences. The shapes are copied as SVG path data from the copy of the set that mkdocs-material
9.7.7 carries (`material/templates/.icons/material/<name>.svg`), the set the documentation site uses. No brand icon of the set is
used. The licence, as that copy carries it (`material/templates/.icons/material/LICENSE`):

```text
Pictogrammers Free License
--------------------------

This icon collection is released as free, open source, and GPL friendly by
the [Pictogrammers](http://pictogrammers.com/) icon group. You may use it
for commercial projects, open source projects, or anything really.

# Icons: Apache 2.0 (https://www.apache.org/licenses/LICENSE-2.0)
Some of the icons are redistributed under the Apache 2.0 license. All other
icons are either redistributed under their respective licenses or are
distributed under the Apache 2.0 license.

# Fonts: Apache 2.0 (https://www.apache.org/licenses/LICENSE-2.0)
All web and desktop fonts are distributed under the Apache 2.0 license. Web
and desktop fonts contain some icons that are redistributed under the Apache
2.0 license. All other icons are either redistributed under their respective
licenses or are distributed under the Apache 2.0 license.

# Code: MIT (https://opensource.org/licenses/MIT)
The MIT license applies to all non-font and non-icon files.
```

Icons in `internal/authoring/web/assets/js/icons.js`, by their names in the set:
`alert-circle-outline`, `alert-outline`, `brightness-4`, `brightness-7`, `brightness-auto`, `chat-outline`, `check-circle-outline`, `clipboard-text-outline`, `code-braces`, `eye-off-outline`, `eye-outline`, `file-document-outline`, `information-outline`, `minus-circle-outline`, `pencil-outline`, `play-circle-outline`, `robot-outline`, `transit-connection-variant`, `webhook`.
