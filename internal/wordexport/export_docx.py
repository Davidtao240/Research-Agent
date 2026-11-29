"""Convert Markdown and optional flow diagrams from UTF-8 stdin to DOCX stdout."""

import argparse
from io import BytesIO
import json
import math
import re
import sys

try:
    from docx import Document
    from docx.enum.text import WD_ALIGN_PARAGRAPH
    from docx.oxml import OxmlElement
    from docx.oxml.ns import qn
    from docx.shared import Cm, Pt
except ImportError:
    sys.exit(3)


HEADING = re.compile(r" {0,3}(#{1,6})[ \t]+(.*)")
LIST_ITEM = re.compile(r" {0,3}([-+*]|[0-9]{1,9}[.)])[ \t]+(.*)")
FENCE = re.compile(r" {0,3}(`{3,}|~{3,})(.*)")
TABLE_SEPARATOR = re.compile(r":?-{3,}:?")
TABLE_PIPE = re.compile(r"\\([\\|])|(\|)")
INLINE = re.compile(
    r"\\(?P<escape>[\\`*_])"
    r"|(?<!`)(?P<ticks>`+)(?P<code>[^`]+)(?P=ticks)(?!`)"
    r"|(?<!\*)(?P<stars>\*{1,3})(?P<star_text>[^\s*](?:[^*]*[^\s*])?)(?P=stars)(?!\*)"
    r"|(?<!\w)(?P<underscores>_{1,3})(?P<under_text>[^\s_](?:[^_]*[^\s_])?)(?P=underscores)(?!\w)"
)
EAST_ASIA_FONT = "Microsoft YaHei"
XML_INVALID = re.compile(r"[\x00-\x08\x0b\x0c\x0e-\x1f\ufffe\uffff]")
CANVAS_WIDTH, CANVAS_HEIGHT = 960, 640
NODE_WIDTH, NODE_HEIGHT = 160, 64
FIGURE_SCALE = 2
FIGURE_STROKE = "#39534a"
ALIGNMENTS = {
    (True, False): WD_ALIGN_PARAGRAPH.LEFT,
    (True, True): WD_ALIGN_PARAGRAPH.CENTER,
    (False, True): WD_ALIGN_PARAGRAPH.RIGHT,
}

PRESET_CONFIGS = {
    "zh_paper": {
        "margins_cm": (2.54, 2.54, 2.54, 2.54),
        "body_font": "SimSun",
        "heading_font": "SimHei",
        "ascii_font": "Times New Roman",
        "body_size_pt": 10.5,
        "line_spacing": 1.5,
        "heading_sizes": {1: 16, 2: 14, 3: 12, 4: 11, 5: 10.5, 6: 10.5},
        "center_h1": False,
        "three_line_table": True,
        "footer_page_number": True,
    },
    "thesis": {
        "margins_cm": (2.5, 2.5, 3.0, 2.5),
        "body_font": "SimSun",
        "heading_font": "SimHei",
        "ascii_font": "Times New Roman",
        "body_size_pt": 12.0,
        "line_spacing": 1.5,
        "heading_sizes": {1: 18, 2: 15, 3: 13, 4: 12, 5: 12, 6: 12},
        "center_h1": True,
        "three_line_table": True,
        "footer_page_number": True,
    },
    "course_report": {
        "margins_cm": (2.54, 2.54, 2.54, 2.54),
        "body_font": "SimSun",
        "heading_font": "SimHei",
        "ascii_font": "Times New Roman",
        "body_size_pt": 11.0,
        "line_spacing": 1.5,
        "heading_sizes": {1: 16, 2: 14, 3: 12, 4: 11, 5: 11, 6: 11},
        "center_h1": False,
        "three_line_table": True,
        "footer_page_number": True,
    },
}


def sanitize_xml(text):
    return XML_INVALID.sub("\ufffd", text)


def has_style(document, name):
    try:
        _ = document.styles[name]
        return True
    except KeyError:
        return False


def add_inline(paragraph, text, *, header=False):
    def add(text):
        run = paragraph.add_run(text)
        if header:
            run.bold = True
        return run

    end = 0
    for match in INLINE.finditer(text):
        if match.start() > end:
            add(text[end:match.start()])
        if match["escape"] is not None:
            add(match["escape"])
        elif match["code"] is not None:
            add(match["code"]).font.name = "Consolas"
        else:
            marker = match["stars"] or match["underscores"]
            run = add(match["star_text"] or match["under_text"])
            if len(marker) >= 2:
                run.bold = True
            if len(marker) % 2:
                run.italic = True
        end = match.end()
    if end < len(text):
        add(text[end:])


def table_cells(line):
    """Split a pipe row while preserving Markdown's escaped pipes."""
    line = line.strip()
    cells, pieces, end = [], [], 0
    for match in TABLE_PIPE.finditer(line):
        pieces.append(line[end:match.start()])
        if match[2] is not None:
            cells.append("".join(pieces).strip())
            pieces = []
        else:
            pieces.append("|" if match[1] == "|" else match[0])
        end = match.end()
    if not cells:
        return []
    if line.startswith("|"):
        cells.pop(0)
    if end < len(line) or pieces:
        pieces.append(line[end:])
        cells.append("".join(pieces).strip())
    return cells


def table_header(lines, index):
    if index + 1 >= len(lines) or "|" not in lines[index]:
        return None
    headers = table_cells(lines[index])
    separator = table_cells(lines[index + 1])
    if 0 < len(headers) <= 63 and len(headers) == len(separator) and all(
        TABLE_SEPARATOR.fullmatch(cell) for cell in separator
    ):
        return headers, [ALIGNMENTS.get((cell.startswith(":"), cell.endswith(":"))) for cell in separator]
    return None


def set_border(parent, edge, val, sz=None, color="000000"):
    el = parent.find(qn(f"w:{edge}"))
    if el is None:
        el = OxmlElement(f"w:{edge}")
        parent.append(el)
    el.set(qn("w:val"), val)
    if sz is not None:
        el.set(qn("w:sz"), str(sz))
    if val != "none":
        el.set(qn("w:space"), "0")
        el.set(qn("w:color"), color)


def apply_three_line_table(table):
    tbl_pr = table._tbl.tblPr
    borders = tbl_pr.find(qn("w:tblBorders"))
    if borders is None:
        borders = OxmlElement("w:tblBorders")
        tbl_pr.append(borders)
    set_border(borders, "top", "single", sz=12)
    set_border(borders, "bottom", "single", sz=12)
    for edge in ("left", "right", "insideH", "insideV"):
        set_border(borders, edge, "none")

    if len(table.rows) > 0:
        for cell in table.rows[0].cells:
            tc_pr = cell._tc.get_or_add_tcPr()
            tc_borders = tc_pr.find(qn("w:tcBorders"))
            if tc_borders is None:
                tc_borders = OxmlElement("w:tcBorders")
                tc_pr.append(tc_borders)
            set_border(tc_borders, "bottom", "single", sz=6)


def add_table(document, columns, alignments, lines, index, *, three_line=False, created=None):
    width = len(columns)
    if three_line or not has_style(document, "Table Grid"):
        table = document.add_table(rows=1, cols=width)
    else:
        table = document.add_table(rows=1, cols=width, style="Table Grid")
    if created is not None:
        created.append(table._tbl)
    header = table.rows[0]
    header._tr.get_or_add_trPr().append(OxmlElement("w:tblHeader"))

    def fill(row, values, heading=False):
        for cell, value, alignment in zip(row.cells, values, alignments):
            paragraph = cell.paragraphs[0]
            paragraph.alignment = alignment
            add_inline(paragraph, value, header=heading)

    fill(header, columns, heading=True)
    while index < len(lines):
        line = lines[index]
        if HEADING.fullmatch(line) or FENCE.fullmatch(line) or LIST_ITEM.fullmatch(line):
            break
        values = table_cells(line)
        if not values or len(values) > width:
            break
        fill(table.add_row(), values)
        index += 1
    if three_line:
        apply_three_line_table(table)
    return index


def list_numbering(document, start):
    # Use Word's built-in decimal definition with a separate counter per list.
    try:
        numbering = document.part.numbering_part.element
        num_id = document.styles["List Number"].element.pPr.numPr.numId.val
        template = numbering.xpath(f"./w:num[@w:numId={num_id}]")[0]
        numbers = numbering.add_num(template.abstractNumId.val)
        numbers.add_lvlOverride(0).add_startOverride(start)
        return numbers.numId
    except Exception:
        return None


def add_list(document, lines, index, first, *, created=None):
    marker = first[1]
    ordered = marker[0].isdigit()
    style_name = "List Number" if ordered else "List Bullet"
    use_style = has_style(document, style_name)
    num_id = list_numbering(document, int(marker[:-1])) if (ordered and use_style) else None
    seq = int(marker[:-1]) if ordered else 1
    while index < len(lines):
        item = LIST_ITEM.fullmatch(lines[index])
        if item is None or item[1][-1] != marker[-1]:
            break
        if use_style and (not ordered or num_id is not None):
            paragraph = document.add_paragraph(style=style_name)
            if num_id is not None:
                paragraph._p.get_or_add_pPr().get_or_add_numPr().get_or_add_numId().val = num_id
            add_inline(paragraph, item[2].rstrip())
        else:
            paragraph = document.add_paragraph()
            prefix = f"{seq}. " if ordered else "• "
            add_inline(paragraph, prefix + item[2].rstrip())
            seq += 1
        if created is not None:
            created.append(paragraph._p)
        index += 1
    return index


def add_fence(document, lines, index, marker, *, created=None):
    end_pattern = re.compile(rf" {{0,3}}{marker[0]}{{{len(marker)},}}[ \t]*")
    start = index
    while index < len(lines) and not end_pattern.fullmatch(lines[index]):
        index += 1
    paragraph = document.add_paragraph()
    paragraph.add_run("\n".join(lines[start:index])).font.name = "Consolas"
    if created is not None:
        created.append(paragraph._p)
    return min(index + 1, len(lines))


def set_east_asia_font(style, east_asia_font=EAST_ASIA_FONT, ascii_font=None):
    fonts = style.element.get_or_add_rPr().get_or_add_rFonts()
    fonts.attrib.pop(qn("w:eastAsiaTheme"), None)
    fonts.set(qn("w:eastAsia"), east_asia_font)
    if ascii_font:
        fonts.attrib.pop(qn("w:asciiTheme"), None)
        fonts.attrib.pop(qn("w:hAnsiTheme"), None)
        fonts.set(qn("w:ascii"), ascii_font)
        fonts.set(qn("w:hAnsi"), ascii_font)


def add_footer_page_number(document):
    for section in document.sections:
        footer = section.footer
        footer.is_linked_to_previous = False
        paragraph = footer.paragraphs[0] if footer.paragraphs else footer.add_paragraph()
        paragraph.alignment = WD_ALIGN_PARAGRAPH.CENTER
        run_begin = paragraph.add_run()
        fld_begin = OxmlElement("w:fldChar")
        fld_begin.set(qn("w:fldCharType"), "begin")
        run_begin._r.append(fld_begin)

        run_instr = paragraph.add_run()
        instr = OxmlElement("w:instrText")
        instr.set(qn("xml:space"), "preserve")
        instr.text = " PAGE "
        run_instr._r.append(instr)

        run_sep = paragraph.add_run()
        fld_sep = OxmlElement("w:fldChar")
        fld_sep.set(qn("w:fldCharType"), "separate")
        run_sep._r.append(fld_sep)

        run_end = paragraph.add_run()
        fld_end = OxmlElement("w:fldChar")
        fld_end.set(qn("w:fldCharType"), "end")
        run_end._r.append(fld_end)


def apply_preset(document, preset):
    if preset == "default":
        headings = [f"Heading {level}" for level in range(1, 7)]
        for name in ["Normal", "List Bullet", "List Number", *headings]:
            if has_style(document, name):
                set_east_asia_font(document.styles[name], EAST_ASIA_FONT)
        return

    cfg = PRESET_CONFIGS[preset]
    top, bottom, left, right = cfg["margins_cm"]
    for section in document.sections:
        section.page_width = Cm(21.0)
        section.page_height = Cm(29.7)
        section.top_margin = Cm(top)
        section.bottom_margin = Cm(bottom)
        section.left_margin = Cm(left)
        section.right_margin = Cm(right)

    for name in ("Normal", "List Bullet", "List Number"):
        if has_style(document, name):
            style = document.styles[name]
            set_east_asia_font(style, cfg["body_font"], cfg["ascii_font"])
            style.font.size = Pt(cfg["body_size_pt"])
            style.paragraph_format.line_spacing = cfg["line_spacing"]

    for level in range(1, 7):
        name = f"Heading {level}"
        if has_style(document, name):
            style = document.styles[name]
            set_east_asia_font(style, cfg["heading_font"], cfg["ascii_font"])
            style.font.size = Pt(cfg["heading_sizes"][level])
            style.font.bold = True
            style.paragraph_format.line_spacing = cfg["line_spacing"]
            if level == 1 and cfg["center_h1"]:
                style.paragraph_format.alignment = WD_ALIGN_PARAGRAPH.CENTER

    if cfg["footer_page_number"]:
        add_footer_page_number(document)


def add_heading_safe(document, level, text):
    style_name = f"Heading {level}"
    if has_style(document, style_name):
        paragraph = document.add_heading(level=level)
        add_inline(paragraph, text)
        return paragraph
    paragraph = document.add_paragraph()
    add_inline(paragraph, text, header=True)
    return paragraph


def append_markdown(document, source, *, three_line=False):
    created = []
    # Preserve Unicode line-separator characters as text rather than splitting on them.
    lines = source.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    pending = []

    def flush_paragraph():
        if pending:
            paragraph = document.add_paragraph()
            add_inline(paragraph, " ".join(pending))
            created.append(paragraph._p)
            pending.clear()

    index = 0
    while index < len(lines):
        line = lines[index]
        if not line.strip():
            flush_paragraph()
            index += 1
        elif fence := FENCE.fullmatch(line):
            flush_paragraph()
            index = add_fence(document, lines, index + 1, fence[1], created=created)
        elif heading := HEADING.fullmatch(line):
            flush_paragraph()
            text = re.sub(r"[ \t]+#+[ \t]*$", "", heading[2]).strip()
            paragraph = add_heading_safe(document, len(heading[1]), text)
            created.append(paragraph._p)
            index += 1
        elif item := LIST_ITEM.fullmatch(line):
            flush_paragraph()
            index = add_list(document, lines, index, item, created=created)
        elif header := table_header(lines, index):
            flush_paragraph()
            index = add_table(document, *header, lines, index + 2, three_line=three_line, created=created)
        else:
            pending.append(line.strip())
            index += 1
    flush_paragraph()
    return created


def assemble(source, *, preset="default"):
    document = Document()
    apply_preset(document, preset)
    three_line = preset != "default" and PRESET_CONFIGS[preset]["three_line_table"]
    append_markdown(document, source, three_line=three_line)
    return document


def replace_placeholders_in_paragraph(paragraph, mapping):
    text = paragraph.text
    if not text or not any(token in text for token in mapping):
        return
    # Prefer replacing inside individual runs to preserve mixed run styles.
    for run in paragraph.runs:
        if any(token in run.text for token in mapping):
            updated = run.text
            for token, value in mapping.items():
                if token in updated:
                    updated = updated.replace(token, value)
            run.text = updated
    # Handle placeholders split across multiple Word XML runs.
    current = paragraph.text
    if any(token in current for token in mapping):
        updated = current
        for token, value in mapping.items():
            if token in updated:
                updated = updated.replace(token, value)
        if paragraph.runs:
            paragraph.runs[0].text = updated
            for extra in paragraph.runs[1:]:
                extra.text = ""
        else:
            paragraph.add_run(updated)


def iter_table_cells(tables):
    for table in tables:
        seen = set()
        for row in table.rows:
            for cell in row.cells:
                tc_id = id(cell._tc)
                if tc_id in seen:
                    continue
                seen.add(tc_id)
                yield cell
                yield from iter_table_cells(cell.tables)


def replace_placeholders_in_container(container, mapping):
    for paragraph in container.paragraphs:
        replace_placeholders_in_paragraph(paragraph, mapping)
    for cell in iter_table_cells(container.tables):
        for paragraph in cell.paragraphs:
            replace_placeholders_in_paragraph(paragraph, mapping)


def assemble_with_template(source, template_path, meta, *, preset="default"):
    try:
        document = Document(template_path)
    except Exception:
        sys.exit(6)

    mapping = {
        "{{title}}": sanitize_xml(str(meta.get("title") or "")),
        "{{author}}": sanitize_xml(str(meta.get("author") or "")),
        "{{date}}": sanitize_xml(str(meta.get("date") or "")),
        "{{abstract}}": sanitize_xml(str(meta.get("abstract") or "")),
    }

    replace_placeholders_in_container(document, mapping)
    for section in document.sections:
        for hf in (
            section.header,
            section.footer,
            section.first_page_header,
            section.first_page_footer,
            section.even_page_header,
            section.even_page_footer,
        ):
            if hf is not None:
                replace_placeholders_in_container(hf, mapping)

    three_line = preset != "default" and PRESET_CONFIGS[preset]["three_line_table"]
    body_inserted = False

    # Replace {{body}} in top-level paragraphs by inserting rendered Markdown blocks in place.
    for paragraph in list(document.paragraphs):
        if "{{body}}" in paragraph.text:
            target = paragraph._p
            created = append_markdown(document, source, three_line=three_line)
            for elem in created:
                target.addprevious(elem)
            if paragraph.text.strip() == "{{body}}":
                parent = target.getparent()
                if parent is not None:
                    parent.remove(target)
            else:
                replace_placeholders_in_paragraph(paragraph, {"{{body}}": ""})
            body_inserted = True
            break

    # Fallback: check if {{body}} sits inside a table cell.
    if not body_inserted:
        for cell in iter_table_cells(document.tables):
            for paragraph in list(cell.paragraphs):
                if "{{body}}" in paragraph.text:
                    plain_body = source.replace("\r\n", "\n").replace("\r", "\n").strip()
                    replace_placeholders_in_paragraph(paragraph, {"{{body}}": plain_body})
                    body_inserted = True
                    break
            if body_inserted:
                break

    if not body_inserted:
        append_markdown(document, source, three_line=three_line)

    return document


def draw_edge(draw, source, target):
    dx, dy = target["x"] - source["x"], target["y"] - source["y"]
    # Intersect the center line with both boxes, as in the workspace diagram.
    fraction = min(NODE_WIDTH / 2 / abs(dx) if dx else math.inf,
                   NODE_HEIGHT / 2 / abs(dy) if dy else math.inf)
    if fraction >= 0.5:
        return
    x1 = (source["x"] + NODE_WIDTH / 2 + dx * fraction) * FIGURE_SCALE
    y1 = (source["y"] + NODE_HEIGHT / 2 + dy * fraction) * FIGURE_SCALE
    x2 = (target["x"] + NODE_WIDTH / 2 - dx * fraction) * FIGURE_SCALE
    y2 = (target["y"] + NODE_HEIGHT / 2 - dy * fraction) * FIGURE_SCALE
    draw.line((x1, y1, x2, y2), fill=FIGURE_STROKE, width=2 * FIGURE_SCALE)
    distance = math.hypot(x2 - x1, y2 - y1)
    ux, uy = (x2 - x1) / distance, (y2 - y1) / distance
    length = min(10 * FIGURE_SCALE, distance)
    half_width = length * 0.4
    base_x, base_y = x2 - ux * length, y2 - uy * length
    draw.polygon([(x2, y2), (base_x - uy * half_width, base_y + ux * half_width),
                  (base_x + uy * half_width, base_y - ux * half_width)], fill=FIGURE_STROKE)


def add_figures(document, figures, font_path):
    try:
        from PIL import Image, ImageDraw, ImageFont
    except ImportError:
        sys.exit(4)
    try:
        # A stream makes Pillow read exactly the configured font, with no
        # automatic search of system font directories on a missing path.
        with open(font_path, "rb") as font_file:
            font = ImageFont.truetype(font_file, 12 * FIGURE_SCALE)
    except (OSError, ValueError):
        sys.exit(5)

    section = document.sections[-1]
    width = section.page_width - section.left_margin - section.right_margin
    if has_style(document, "Caption"):
        set_east_asia_font(document.styles["Caption"])
    for figure in figures:
        with Image.new("RGB", (CANVAS_WIDTH * FIGURE_SCALE, CANVAS_HEIGHT * FIGURE_SCALE), "white") as image:
            draw = ImageDraw.Draw(image)
            nodes = {node["id"]: node for node in figure["nodes"]}
            for edge in figure["edges"] or []:
                draw_edge(draw, nodes[edge["from"]], nodes[edge["to"]])
            for node in nodes.values():
                x, y = node["x"] * FIGURE_SCALE, node["y"] * FIGURE_SCALE
                draw.rounded_rectangle(
                    (x, y, x + NODE_WIDTH * FIGURE_SCALE, y + NODE_HEIGHT * FIGURE_SCALE),
                    radius=6 * FIGURE_SCALE, fill="#f5f8f6", outline=FIGURE_STROKE, width=2 * FIGURE_SCALE,
                )
                label = node["label"]
                offsets = range(0, len(label), 12)
                baseline = y + (NODE_HEIGHT / 2 + 5 - (len(offsets) - 1) * 9) * FIGURE_SCALE
                for offset in offsets:
                    draw.text((x + NODE_WIDTH / 2 * FIGURE_SCALE, baseline), label[offset:offset + 12],
                              font=font, fill="#172920", anchor="ms")
                    baseline += 18 * FIGURE_SCALE

            picture = document.add_paragraph()
            picture.alignment = WD_ALIGN_PARAGRAPH.CENTER
            picture.paragraph_format.keep_with_next = True
            with BytesIO() as png:
                image.save(png, format="PNG")
                picture.add_run().add_picture(png, width=width)
        caption_style = "Caption" if has_style(document, "Caption") else None
        caption = document.add_paragraph(sanitize_xml(figure["caption"]), style=caption_style)
        caption.alignment = WD_ALIGN_PARAGRAPH.CENTER


def parse_args(argv):
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument("--probe", action="store_true")
    parser.add_argument("--figures", action="store_true")
    parser.add_argument("--preset", default="default")
    parser.add_argument("--template", default=None)
    parser.add_argument("--meta-json", dest="meta_json", default=None)
    try:
        args = parser.parse_args(argv)
    except SystemExit:
        sys.exit(7)
    if args.preset not in ("default", *PRESET_CONFIGS.keys()):
        sys.exit(7)
    return args


def main():
    args = parse_args(sys.argv[1:])
    source = sys.stdin.buffer.read().decode("utf-8-sig", errors="replace")
    payload = json.loads(source) if args.figures else None
    if payload is not None:
        source = payload["source"].removeprefix("\ufeff")

    meta = {}
    if args.meta_json:
        try:
            parsed_meta = json.loads(args.meta_json)
            if not isinstance(parsed_meta, dict):
                sys.exit(7)
            meta = parsed_meta
        except Exception:
            sys.exit(7)

    # Replace characters forbidden in XML 1.0 before handing text to Word.
    sanitized_source = sanitize_xml(source)
    if args.template:
        document = assemble_with_template(sanitized_source, args.template, meta, preset=args.preset)
    else:
        document = assemble(sanitized_source, preset=args.preset)

    if payload is not None:
        add_figures(document, payload["figures"], payload["fontPath"])
    output = BytesIO()
    document.save(output)
    if args.probe:
        from docx import __version__

        output.seek(0)
        if Document(output).paragraphs[0].text != "组件检查":
            raise ValueError("Word probe did not preserve the sample heading")
        print(__version__)
        return
    sys.stdout.buffer.write(output.getbuffer())


if __name__ == "__main__":
    main()
