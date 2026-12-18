# README patterns research

Fetched 2026-12-18. READMEs were read from each repo's default branch. "Leaves out" means it is not in the README itself. It may exist elsewhere.

## 1. How the top repos present themselves

### scrcpy

Source: https://github.com/Genymobile/scrcpy/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | A `[!WARNING]` about fake download sites comes first. Then title with version, a 128 px SVG icon floated right, a one-paragraph description, and three large download badges (Linux, Windows, macOS). No tagline. |
| Order | Description, badges, screenshot, "It focuses on", features, Prerequisites, Get the app, Must-know tips, Usage examples, User documentation, Resources, Articles, Contact, Donate, License |
| Shows product | One static screenshot |
| Selling points | Short bold labels with numbers: fps, resolution, latency "35~70ms" linked to proof, startup time |
| Install | Three links to per-OS pages in `doc/` |
| Controls | Four "must-know tips" with `<kbd>`, then a link to the full shortcuts page |
| Requirements / FAQ | Short Prerequisites with one common error and its fix. FAQ is a separate file. |
| Leaves out | GIF, diagram, full shortcut table, troubleshooting section |

### Sunshine

Source: https://github.com/LizardByte/Sunshine/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | Centered 256 px SVG logo, name, one-line tagline ("Self-hosted game stream host for Moonlight."), then many badges. Some use `<picture>` for light and dark. |
| Order | About, Feature Compatibility, System Requirements, Support, Sponsors, Contributors |
| Shows product | No screenshot or diagram |
| Install | No steps. Links to the website and docs. |
| Controls | None |
| Requirements / FAQ | Large HTML tables with ✅ 🟡 ❌ ➖ and a legend. Minimum, 4K and HDR hardware. Support is one link. |
| Leaves out | Quick start, screenshots, FAQ. The tables take most of the page. |

### Moonlight (moonlight-qt)

Source: https://github.com/moonlight-stream/moonlight-qt/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | Plain title, one sentence, community links, three small badges. No logo. |
| Order | Intro, Features, Downloads, Nightly Builds, Special Thanks, Building, Contribute |
| Shows product | Nothing visual |
| Install | List of download links by platform |
| Controls | None |
| Requirements / FAQ | Build requirements only, plus Steam Link limits. No FAQ. |
| Leaves out | Screenshots, user quick start, shortcuts, troubleshooting |

### RustDesk

Source: https://github.com/rustdesk/rustdesk/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | Centered SVG logo banner with tagline, a jump-link row, about 30 language links, then a `[!Caution]` misuse notice |
| Order | Chat links, intro, one image, FAQ and download links, store badges, Dependencies, build steps, File Structure, Screenshots |
| Shows product | One image near the top and four screenshots at the very bottom |
| Install | Bold "BINARY DOWNLOAD" link and store badge images. Most of the page is build steps. |
| Controls | None |
| Requirements / FAQ | Build dependencies per distro. FAQ is a wiki link. |
| Leaves out | How to use it, end-user requirements, shortcuts |

### LocalSend

Source: https://github.com/localsend/localsend/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | Title, two badges, link row, languages, one plain sentence, then a table of contents |
| Order | About, Sponsors, Screenshots, Download, How It Works, Dependency Hierarchy, Getting Started, CLI, Contributing, Troubleshooting, Building, Contributors |
| Shows product | Phone and PC screenshots side by side (`height="300"`). One SVG diagram (dependencies, not data flow). |
| Install | Table with one column per platform. A second table gives minimum OS versions. |
| Controls | CLI examples only |
| Requirements / FAQ | A firewall port table, a note on router AP isolation, and a troubleshooting table (issue, platform, fix) |
| Leaves out | GIF, GUI walkthrough |

### Weylus (closest to Fingertip: tablet or phone browser controls a PC)

Source: https://github.com/H-M-H/Weylus/blob/HEAD/Readme.md

| Item | What it does |
|---|---|
| Header | Title, one build badge, one sentence |
| Order | GIF, Table of Contents, Features, Installation, Running (with per-OS notes), Building, How does this work?, FAQ |
| Shows product | An animated GIF of real use, right under the tagline |
| Install | Download a release, run it, open the URL or scan the QR code. Says only a modern browser is needed. |
| Controls | Prose on fullscreen (add to home screen) and keyboard. No gesture table. |
| Requirements / FAQ | Browser versions, firewall ports, a warning that there is no encryption, and a Q/A FAQ |
| Leaves out | Logo, static diagram, latency numbers |

### Deskreen CE

Source: https://github.com/pavlobu/deskreen/blob/HEAD/README.md

| Item | What it does |
|---|---|
| Header | Title, platform badge, download count, logo, tagline as a large heading, website and donate links |
| Order | What it is, YouTube link, FAQ link, Prerequisites (build), custom IP flag, Maintainer, License, Thanks |
| Shows product | Logo only |
| Install | Four build commands. End users are sent to the website. |
| Controls | None |
| Requirements / FAQ | Node and npm versions. FAQ on the website. |
| Leaves out | Screenshots, end-user quick start |

### KDE Connect and Tailscale

Sources: https://github.com/KDE/kdeconnect-kde/blob/HEAD/README.md and https://github.com/tailscale/tailscale/blob/HEAD/README.md

| Item | KDE Connect | Tailscale |
|---|---|---|
| Header | Title and one sentence. No badges. | Title, URL, tagline. No badges. |
| Order | Features, wiki, platforms, install, How does it work?, contributing, license | Overview, Using, Other clients, Building, Bugs, Contributing, About, Legal |
| Shows product | No images. A JSON packet example. | No images |
| Install | Per-OS notes | Link to packages, `go install` for builds |
| Controls / FAQ | Feature bullets. No FAQ. | Neither |

Both READMEs are aimed at developers. They are not good visual models.

### Across the set

- The first screen says what it is in one sentence.
- Only scrcpy, LocalSend, RustDesk and Weylus show the product. Weylus is the only one with a GIF.
- None of these READMEs has a data-flow architecture diagram.
- Long material goes to `doc/`, a wiki or a website (scrcpy, Sunshine, RustDesk).

## 2. What renders on github.com

Two kinds of evidence are used here. "Docs" means docs.github.com. "API test" means I sent test snippets to GitHub's Markdown endpoint (`mode: markdown`, https://docs.github.com/en/rest/markdown/markdown). The API output is close to a README page but not identical. It did not convert alerts and did not draw Mermaid.

### Mermaid

- Docs: a fenced `mermaid` block renders in Markdown files, issues, PRs, discussions and wikis. Flowcharts, sequence diagrams and pie charts are named, "and more". https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/creating-diagrams
- Docs: the full list of types and the version are not published. A `mermaid` block containing only `info` shows the version in use. Same URL.
- `xychart-beta`: not mentioned in the docs. GitHub's Mermaid viewer script has an xychart detector matching both `xychart` and `xychart-beta`, so it should render. It was not checked on a live page. https://viewscreen.githubusercontent.com/static/assets/mermaidMarkdown-20b4b27cacbfaf2217dc.js (file name changes with each GitHub release)
- Docs: known issues are extra padding under sequence diagrams and broken actor popover menus. https://docs.github.com/en/repositories/working-with-files/using-files/working-with-non-code-files
- Docs also support `geojson`, `topojson` and `stl` blocks. https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/creating-diagrams

### Text features

| Feature | Works? | Notes | Source |
|---|---|---|---|
| Alerts `[!NOTE]` `[!TIP]` `[!IMPORTANT]` `[!WARNING]` `[!CAUTION]` | Yes | Docs advise one or two per page, not back to back. They cannot be nested inside other elements. | https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax#alerts |
| `<details>` / `<summary>` | Yes | Markdown works inside. `<details open>` starts expanded. The docs example leaves a blank line after `</summary>`. | https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/organizing-information-with-collapsed-sections |
| Tables | Yes | Blank line before. Column alignment with `:`. | https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/organizing-information-with-tables |
| Task lists | Yes | `- [ ]` and `- [x]` | https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax#task-lists |
| Footnotes | Yes | Shown at the bottom. Not in wikis. | https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax#footnotes |
| `<kbd>` | Yes | I found no docs statement. The API test kept it, and scrcpy uses it. | https://github.com/Genymobile/scrcpy/blob/HEAD/README.md |
| `<sub>` `<sup>` `<ins>` `<br>` | Yes | | https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax |
| Outline / anchors | Yes | GitHub builds a table of contents from headings. | https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes |

A README is cut off after 500 KiB. https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes

### Images

- **`<picture>` with `prefers-color-scheme`:** supported. Use two `<source>` tags and a fallback `<img>`. https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/quickstart-for-writing-on-github
- **Relative paths:** supported and recommended. They follow the current branch. A leading `/` means the repo root. https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax#relative-links
- **Formats:** PNG, JPG, GIF and SVG display. https://docs.github.com/en/repositories/working-with-files/using-files/working-with-non-code-files
- **SVG limits:** docs say "SVGs don't currently support inline scripting or animation". Firefox may fail to render SVGs on GitHub. Same URL. So do not rely on an animated SVG. Use a GIF for motion.
- **SVG through `<img>`:** browsers disable JavaScript and block external resources such as web fonts, images and stylesheets. Inline them as `data:` URLs. https://developer.mozilla.org/en-US/docs/Web/SVG/Guides/SVG_as_an_image
- **External images** are proxied through GitHub's Camo service. https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-anonymized-urls
- **Uploads:** images and GIFs up to 10 MB. Video (`.mp4`, `.mov`, `.webm`) up to 10 MB on a free plan. H.264 is advised. https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/attaching-files

### HTML that is kept or stripped

- GitHub sanitizes the HTML and removes `script` tags, inline styles, and `class` or `id` attributes. https://github.com/github/markup
- The GFM spec also filters `<title>`, `<textarea>`, `<style>`, `<xmp>`, `<iframe>`, `<noembed>`, `<noframes>`, `<script>`, `<plaintext>`. https://github.github.com/gfm/#disallowed-raw-html-extension-

API test results:

| Input | Result |
|---|---|
| `align`, `width`, `height`, `valign` on `p`, `div`, `img`, `td` | Kept |
| `style="..."`, `class`, `bgcolor`, `onerror` | Removed |
| `id="y"` | Renamed to `user-content-y` |
| `<style>`, `<script>`, `<iframe>` | Shown as literal text |
| Inline `<svg>` | Removed |
| `<video src="a.mp4">` | Removed |
| `<kbd>`, `<sub>`, `<br>`, `<details open>`, `<picture>`, `<table>` | Kept |

## 3. Recommendations for Fingertip

These are my judgment, based on the above and on the current `README.md` and `docs/STATUS.md`.

1. **Short centered header.** Small SVG logo (about 128 px), name, one sentence, and three or four badges at most (Windows 11, iOS Safari, Go, NVENC). Use static badges. The repo is private, so badges that read repo data will likely fail (not tested). Skip Sunshine's badge wall.
2. **Show it first.** Put one short GIF or photo of the iPhone driving the laptop right under the tagline, as Weylus does. Keep it under 10 MB. Blur anything private on the screen.
3. **A few hard numbers,** scrcpy style: 1440p60, about 65 ms, about 0.6% CPU, nothing to the internet. State the conditions. The 65 ms was measured on 5 GHz, at 8 Mbit/s, on a mostly still screen (`docs/phase0-latency-verdict.md`), and the default is now 20M.
4. **One Mermaid flowchart** to replace the ASCII art: screen → ddagrab → NVENC → WebRTC → Safari, and touches → data channel → SendInput. Keep it under about 8 nodes so it reads on a phone. None of the repos above does this, so it is a cheap way to stand out.
5. **Quick start of three or four numbered steps:** run, scan the QR code, Add to Home Screen, use 5 GHz. Put prerequisites just above (Windows 11, NVIDIA GPU, Go, FFmpeg, iPhone). Remove the personal `C:\Users\...` path and move the PATH one-liner into `<details>`.
6. **Controls as tables,** one per mode (Trackpad, Touch, Zoom), instead of one table with blank cells. Use `<kbd>` for PC keys. Keep these in the README. The gesture list is short and is the thing you look up most.
7. **Troubleshooting table** (symptom, cause, fix) like LocalSend's: delay or freezes (2.4 GHz), no connection (firewall with Public ticked), yellow dot (weak Wi-Fi), UAC or lock screen not responding.
8. **At most two alerts:** one `[!IMPORTANT]` for 5 GHz, and one `[!WARNING]` that the page is plain HTTP, so use it only on a trusted home network. Keep Limits as a short plain list.
9. **Push depth down.** Encoder settings, the bitrate ladder, the load table and dev probe go in `<details>` or `docs/`. An `xychart-beta` latency chart (2.4 GHz about 170 ms vs 5 GHz about 65 ms) is optional. Preview it on a branch first.
10. **Avoid:** a hand-written table of contents (GitHub has Outline), inline CSS, `<video>` tags, animated SVG, large comparison matrices, sponsor or contributor blocks, and claims about things not yet tested on the iPhone (`docs/STATUS.md`, "Pending"). Use relative image paths, and `<picture>` only if a logo or diagram image looks bad in dark mode.
