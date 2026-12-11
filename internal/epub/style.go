package epub

const stylesheet = `/* Xteink X4: 480x800, grayscale, no flexbox or CSS variables. */
html, body { margin: 0; padding: 0; }
body {
  font-family: Georgia, "Times New Roman", "DejaVu Serif", serif;
  font-size: 1em;
  line-height: 1.55;
  color: #111;
  background: #fff;
  padding: 1.1em 1.15em 2em;
  text-align: left;
  hyphens: auto;
  -webkit-hyphens: auto;
}
h1, h2, h3, h4, h5, h6 {
  font-weight: 700;
  line-height: 1.22;
  margin: 1.15em 0 0.45em;
  page-break-after: avoid;
}
h1 { font-size: 1.48em; margin-top: 0.15em; letter-spacing: -0.01em; }
h2 { font-size: 1.2em; }
h3 { font-size: 1.06em; }
h4, h5, h6 { font-size: 1em; }
p { margin: 0 0 0.85em; }
a { color: #111; text-decoration: underline; }
strong, b { font-weight: 700; }
em, i { font-style: italic; }
small { font-size: 0.85em; }

.kicker {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.7em;
  letter-spacing: 0.08em;
  text-transform: uppercase;
  color: #555;
  margin: 0 0 0.65em;
}
.byline {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.82em;
  color: #444;
  margin: -0.15em 0 1.15em;
}
.dek {
  font-size: 0.92em;
  color: #333;
  margin: 0.4em 0 1.2em;
}
.article { margin-top: 0.6em; }
.article p:first-child { margin-top: 0; }

blockquote {
  margin: 1.15em 0;
  padding: 0.15em 0 0.15em 0.9em;
  border-left: 3px solid #777;
  color: #222;
  font-style: italic;
}
blockquote p { margin-bottom: 0.5em; }

pre {
  white-space: pre-wrap;
  white-space: -moz-pre-wrap;
  white-space: -pre-wrap;
  white-space: -o-pre-wrap;
  word-wrap: break-word;
  word-break: break-word;
  overflow-wrap: anywhere;
  background: #f2f2f2;
  border-left: 2px solid #999;
  padding: 0.7em 0.75em;
  margin: 1.1em 0;
  font-size: 0.8em;
  line-height: 1.45;
}
code, kbd, samp {
  font-family: "DejaVu Sans Mono", "Courier New", monospace;
  font-size: 0.88em;
  word-break: break-word;
}
pre code { font-size: 1em; background: transparent; padding: 0; white-space: inherit; }

img {
  max-width: 100%;
  height: auto;
  display: block;
  margin: 1em auto;
  page-break-inside: avoid;
}
figure { margin: 1.2em 0; page-break-inside: avoid; }
figcaption {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.78em;
  line-height: 1.4;
  color: #555;
  text-align: center;
  margin-top: 0.4em;
}

table {
  border-collapse: collapse;
  width: 100%;
  margin: 1em 0;
  font-size: 0.82em;
  page-break-inside: avoid;
}
th, td { border: 1px solid #999; padding: 0.32em 0.38em; text-align: left; vertical-align: top; }
th { background: #eee; font-weight: 700; }
caption { font-size: 0.8em; color: #555; margin-bottom: 0.4em; }

ul, ol, dl { margin: 0 0 0.9em 1.1em; padding: 0; }
li { margin: 0.25em 0; }
dt { font-weight: 700; }
dd { margin: 0 0 0.5em 1em; }

hr { border: 0; border-top: 1px solid #bbb; margin: 1.6em 0; }
sub, sup { font-size: 0.72em; line-height: 0; }

.placeholder {
  border: 1px dashed #888;
  padding: 0.8em 0.9em;
  margin: 0.8em 0 1.2em;
  font-size: 0.92em;
}
.placeholder p:last-child { margin-bottom: 0; }
.placeholder-url {
  font-family: "DejaVu Sans Mono", "Courier New", monospace;
  font-size: 0.72em;
  line-height: 1.4;
  word-break: break-all;
  color: #444;
}

.qr {
  text-align: center;
  margin: 2em 0 0;
  border-top: 1px solid #bbb;
  padding-top: 0.9em;
}
.qr img { margin: 0 auto 0.35em; }
.qr-url {
  font-family: "DejaVu Sans Mono", "Courier New", monospace;
  font-size: 0.62em;
  line-height: 1.4;
  color: #444;
  word-break: break-all;
  margin: 0;
}

/* Overview */
.overview .masthead {
  border-bottom: 3px double #111;
  padding-bottom: 1em;
  margin-bottom: 1.4em;
}
.brand {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.68em;
  font-weight: 700;
  letter-spacing: 0.16em;
  text-transform: uppercase;
  color: #555;
  margin: 0 0 0.5em;
}
.overview h1 { font-size: 1.75em; margin: 0 0 0.35em; }
.overview .dek { font-size: 0.88em; margin: 0; }
.overview .note {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.78em;
  color: #555;
  border-left: 2px solid #aaa;
  padding-left: 0.7em;
  margin: 0.9em 0 0;
}
.overview section.source { margin-bottom: 1.5em; }
.overview section.source h2 {
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.8em;
  letter-spacing: 0.07em;
  text-transform: uppercase;
  color: #222;
  border-top: 1px solid #ccc;
  padding-top: 0.9em;
  margin: 0 0 0.55em;
}
.source-list, .chapter-list, .nested { list-style: none; margin: 0; padding: 0; }
.source-list > li {
  border-bottom: 1px dotted #ddd;
  padding: 0.42em 0;
}
.source-list a { text-decoration: underline; text-underline-offset: 2px; font-weight: 700; }
.source-list .nested a { font-weight: 400; }
.source-list .nested > li { border: 0; padding: 0.2em 0 0.2em 0.8em; }
.mins {
  display: block;
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.7em;
  color: #666;
  margin-top: 0.12em;
}
.overview-footer {
  border-top: 1px solid #ccc;
  margin-top: 2em;
  padding-top: 0.7em;
  font-family: -apple-system, "Helvetica Neue", Arial, sans-serif;
  font-size: 0.68em;
  color: #666;
}
.overview-footer p { margin: 0; }
.nav-mins { font-size: 0.8em; color: #555; }
`
