"""Render the benchmark guide from Pandoc's headings, paragraphs and tables."""

import re
import sys
from html import escape
from pathlib import Path
from xml.etree import ElementTree as ET


def text(node):
    return " ".join("".join(node.itertext()).split())


def html(node):
    return ET.tostring(node, encoding="unicode", method="html").strip()


def nav_item(heading, label=None):
    title = label or text(heading)
    return f'<li><a href="#{heading.get("id")}">{escape(title)}</a></li>'


def short_title(heading):
    title = text(heading).replace("July and August", "Jul–Aug").replace(" and ", " & ")
    return re.sub(r"\b([A-Z][a-z]{2})[a-z]+(?= \d{4})", r"\1", title)


def pill(value):
    valid, attempts = value.split("/")
    state = " session-pill-full" if valid == attempts else ""
    return f'<span class="session-pill{state}">{value}</span>'


def metric(label, values):
    # Scores have a fixed scale. Time and cost are relative to this column only.
    scores = label.endswith("score")
    numbers = [float(v.strip("$s")) for v in values]
    low, high = min(numbers), max(numbers)
    best, worst = (high, low) if scores else (low, high)
    scale = 10 if scores else high
    for value, number in zip(values, numbers):
        highlight = number == best
        muted = not highlight and number == worst
        ink = (
            " metric-val-best"
            if highlight
            else " metric-val-low"
            if muted and not value.startswith("$")
            else ""
        )
        bar = " bar-fill-best" if highlight else " bar-fill-muted" if muted else ""
        yield (
            f'<span class="metric-cell"><span class="metric-val{ink}">{value}</span>'
            f'<span class="bar-track" aria-hidden="true"><span class="bar-fill{bar}" '
            f'style="width: {number / scale:.1%}"></span></span></span>'
        )


def render_table(table, caption, badges=None):
    labels = [text(th) for th in table.findall("thead/tr/th")]
    rows = table.findall("tbody/tr")
    columns = []
    for index, label in enumerate(labels[1:], 1):
        cells = [row[index] for row in rows]
        values = [text(cell) for cell in cells]
        # The early tests mix different dates, so don't rank their timings.
        if "Date" not in labels and (
            label in ("Page score", "Session score", "Median time") or values[0].startswith("$")
        ):
            column = list(metric(label, values))
        elif label.startswith("Valid ") or label == "Checks passed":
            column = [pill(v) for v in values]
        elif label in ("Plan pages", "Add context", "Extract projects"):
            scores, counts = zip(*(v.split(" · ") for v in values))
            column = [
                f'<span class="combined">{bar} {pill(count)}</span>'
                for bar, count in zip(metric("score", scores), counts)
            ]
        else:
            column = [html(cell[0]) if len(cell) else escape(text(cell)) for cell in cells]
        columns.append(column)

    lines = [
        '<div class="table-card"><table class="data-table">',
        f"<caption>{escape(caption)}</caption>",
        '<thead><tr><th scope="col">' + escape(labels[0]) + "</th>",
    ]
    lines.extend(f'<th scope="col" class="num">{escape(label)}</th>' for label in labels[1:])
    lines.append("</tr></thead><tbody>")
    for i, row in enumerate(rows):
        model = escape(text(row[0]))
        if badges and model in badges:
            model = f'<span class="model-cell"><span>{model}</span>{badges[model]}</span>'
        lines.append(f'<tr><th scope="row">{model}</th>')
        for label, col in zip(labels[1:], columns):
            lines.append(f'<td class="num" data-label="{escape(label)}">{col[i]}</td>')
        lines.append("</tr>")
    lines.append("</tbody></table></div>")
    return "\n".join(lines)


def archive_entry(heading, blocks):
    title = escape(text(heading))
    body = "\n".join(
        render_table(b, text(heading)) if b.tag == "table" else html(b) for b in blocks
    )
    # Target the content so native fragment navigation opens the disclosure.
    return f'''<details class="archive-item">
  <summary class="archive-summary"><span class="archive-title">{title}</span>
    <svg class="archive-chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="m8.5 10.5 3.5 3.5 3.5-3.5"/></svg>
  </summary>
  <div class="archive-body" id="{heading.get("id")}">{body}</div>
</details>'''


doc = ET.fromstring(f"<article>{sys.stdin.read()}</article>")
title, lead, *blocks = doc
title.set("class", "guide-title")
lead.set("class", "guide-lead")
sections = []
for block in blocks:
    if block.tag == "h2":
        sections.append((block, []))
    else:
        sections[-1][1].append(block)

(latest, current), *archive, (methods, notes) = sections
date = text(latest).split(":")[0]
intro, overview, setup, *rest = current
intro.set("class", "section-sub")
setup_link = setup.find("a")
setup_link.set("class", "btn-link")
setup_link.text = text(setup_link) + " →"

# The two bold cells in the overview mark the editorial recommendations.
rows = overview.findall("tbody/tr")
(session,) = [row for row in rows if row[3].find("strong") is not None]
(budget,) = [row for row in rows if row[1].find("strong") is not None]
badges = {
    escape(text(session[0])): '<span class="model-badge">Session mining pick</span>',
    escape(text(budget[0])): '<span class="model-badge model-badge-blue">Lowest page cost</span>',
}

subsections = []
subheads = []
for block in rest:
    if block.tag == "h3":
        subheads.append(block)
        block.set("class", "subsection-heading")
    elif block.tag == "table":
        subsections.append(render_table(block, f"{text(subheads[-1])}, {date}"))
        continue
    else:
        block.set("class", "subsection-note")
    subsections.append(html(block))

methods.set("class", "section-heading")
template = Path("templates/models.html").read_text()
print(
    template.format(
        date=escape(date),
        tables=len(doc.findall("table")),
        rows=len(doc.findall("table/tbody/tr")),
        title=html(title),
        lead=html(lead),
        session=[escape(text(c)) for c in session],
        budget=[escape(text(c)) for c in budget],
        latest_id=latest.get("id"),
        latest=escape(text(latest)),
        intro=html(intro),
        overview=render_table(
            overview, f"Page writing and session mining, {date} (blind scores out of 10)", badges
        ),
        setup=html(setup_link),
        subsections="\n".join(subsections),
        archive="\n".join(archive_entry(h, body) for h, body in archive),
        runs=len(archive),
        methods=html(methods),
        notes="\n".join(map(html, notes)),
        latest_nav=escape(short_title(latest)),
        mobile_nav="\n".join(map(nav_item, subheads)),
        task_nav="\n".join(
            nav_item(h, label)
            for h, label in zip(subheads, ["Planning & extraction", "Atomic facts", "Speed & cost"])
        ),
        history_nav="\n".join(nav_item(h, short_title(h)) for h, _ in archive),
    )
)
