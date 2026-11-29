package workbench

import (
	"context"
	"encoding/xml"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"
)

const (
	experimentPlotRevision     = "paired-scatter-v1"
	experimentBarPlotRevision  = "paired-bar-v1"
	experimentLinePlotRevision = "paired-line-v1"
)

type experimentPoint struct {
	row               experimentRow
	baseline, variant *big.Rat
}

func renderExperimentPlot(ctx context.Context, report experimentComparisonReport, source string) (string, error) {
	var points []experimentPoint
	skipped := 0
	var low, high *big.Rat
	var lowText, highText string
	include := func(value *big.Rat, text string) {
		if low == nil || value.Cmp(low) < 0 {
			low, lowText = value, text
		}
		if high == nil || value.Cmp(high) > 0 {
			high, highText = value, text
		}
	}
	err := scanExperimentRows(ctx, source, func(row experimentRow, baseline, variant *big.Rat) {
		if row.Missing != "" {
			skipped++
			return
		}
		points = append(points, experimentPoint{row, baseline, variant})
		include(baseline, row.Baseline)
		include(variant, row.Variant)
	})
	if err != nil {
		return "", err
	}
	if len(points) == 0 || len(points) != report.Metrics.PairedRows || skipped != report.Metrics.SkippedRows {
		return "", errExperimentEvidence
	}

	const left, top, size = 124, 72, 360
	span := new(big.Rat).Sub(high, low)
	var normalized big.Rat
	position := func(value *big.Rat) float64 {
		if span.Sign() == 0 {
			return size / 2
		}
		normalized.Sub(value, low)
		normalized.Quo(&normalized, span)
		fraction, _ := normalized.Float64()
		return fraction * size
	}
	var out strings.Builder
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 570 582" width="570" height="582" role="img" aria-labelledby="plot-title plot-desc">`)
	out.WriteString(`<title id="plot-title">基线与方案配对散点图</title><desc id="plot-desc">横轴为基线，纵轴为方案，虚线表示两列数值相等。</desc><metadata>`)
	fmt.Fprintf(&out, "renderer=%s; method=%s", experimentPlotRevision, experimentComparisonMethod)
	if report.Input.VersionID != "" {
		out.WriteString("; version=")
		_ = xml.EscapeText(&out, []byte(report.Input.VersionID))
	}
	fmt.Fprintf(&out, `; sha256=%s</metadata><rect width="570" height="566" fill="#fff"/><g font-family="sans-serif" fill="#172920"><text x="124" y="32" font-size="20" font-weight="bold">基线与方案配对散点图</text><text x="124" y="55" font-size="13">%d 行参与计算 · %d 行因缺失跳过</text>`, report.Input.SHA256, len(points), skipped)
	fmt.Fprintf(&out, `<rect x="%d" y="%d" width="%d" height="%d" fill="#f5f8f6" stroke="#a6bbb2"/><path d="M%d %dL%d %d" stroke="#556c63" stroke-dasharray="6 5"/>`, left, top, size, size, left, top+size, left+size, top)
	shortLabel := func(value *big.Rat, exact string) string {
		if len(exact) <= 14 {
			return exact
		}
		return new(big.Float).SetPrec(64).SetRat(value).Text('g', 6)
	}
	lowLabel, highLabel := shortLabel(low, lowText), shortLabel(high, highText)
	if span.Sign() != 0 && lowLabel == highLabel {
		lowLabel, highLabel = "下界", "上界"
	}
	tick := func(value *big.Rat, label, exact string) {
		pixel := position(value)
		fmt.Fprintf(&out, `<text x="%.2f" y="456" text-anchor="middle" font-size="12"><title>%s</title>%s</text><text x="115" y="%.2f" text-anchor="end" font-size="12"><title>%s</title>%s</text>`, left+pixel, exact, label, top+size-pixel+4, exact, label)
	}
	tick(low, lowLabel, lowText)
	if span.Sign() != 0 {
		tick(high, highLabel, highText)
	}
	out.WriteString(`<text x="304" y="486" text-anchor="middle" font-size="15">基线</text><text transform="translate(24 252) rotate(-90)" text-anchor="middle" font-size="15">方案</text></g><g fill="#08685a" fill-opacity="0.68">`)
	for _, point := range points {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		fmt.Fprintf(&out, `<circle cx="%.2f" cy="%.2f" r="3" data-line="%d"><title>CSV 第 %d 行 · 基线 %s · 方案 %s</title></circle>`,
			left+position(point.baseline), top+size-position(point.variant), point.row.Line, point.row.Line, point.row.Baseline, point.row.Variant)
	}
	out.WriteString(`</g>`)
	fmt.Fprintf(&out, `<g font-family="sans-serif" fill="#172920"><text x="124" y="519" font-size="12">虚线表示两值相等。重合的点可在原始行证据中逐条核对。</text><text x="124" y="542" font-size="11">来源 SHA-256</text><text x="124" y="559" font-family="monospace" font-size="10">%s</text></g></svg>`, report.Input.SHA256)
	return out.String(), nil
}

func shortPlotLabel(value *big.Rat, exact string) string {
	if len(exact) <= 14 {
		return exact
	}
	return new(big.Float).SetPrec(64).SetRat(value).Text('g', 6)
}

func writePlotMetadata(out *strings.Builder, renderer string, report experimentComparisonReport) {
	out.WriteString("<metadata>")
	fmt.Fprintf(out, "renderer=%s; method=%s", renderer, experimentComparisonMethod)
	if report.Input.VersionID != "" {
		out.WriteString("; version=")
		_ = xml.EscapeText(out, []byte(report.Input.VersionID))
	}
	fmt.Fprintf(out, "; sha256=%s</metadata>", report.Input.SHA256)
}

func scanExperimentPoints(ctx context.Context, report experimentComparisonReport, source string) ([]experimentPoint, int, *big.Rat, *big.Rat, string, string, error) {
	var points []experimentPoint
	skipped := 0
	var low, high *big.Rat
	var lowText, highText string
	include := func(value *big.Rat, text string) {
		if low == nil || value.Cmp(low) < 0 {
			low, lowText = value, text
		}
		if high == nil || value.Cmp(high) > 0 {
			high, highText = value, text
		}
	}
	err := scanExperimentRows(ctx, source, func(row experimentRow, baseline, variant *big.Rat) {
		if row.Missing != "" {
			skipped++
			return
		}
		points = append(points, experimentPoint{row, baseline, variant})
		include(baseline, row.Baseline)
		include(variant, row.Variant)
	})
	if err != nil {
		return nil, 0, nil, nil, "", "", err
	}
	if len(points) == 0 || len(points) != report.Metrics.PairedRows || skipped != report.Metrics.SkippedRows {
		return nil, 0, nil, nil, "", "", errExperimentEvidence
	}
	return points, skipped, low, high, lowText, highText, nil
}

func renderExperimentBarPlot(ctx context.Context, report experimentComparisonReport, source string) (string, error) {
	points, skipped, _, _, _, _, err := scanExperimentPoints(ctx, report, source)
	if err != nil {
		return "", err
	}
	baseExact := strings.TrimSpace(report.Metrics.BaselineMean.String())
	varExact := strings.TrimSpace(report.Metrics.VariantMean.String())
	diffExact := strings.TrimSpace(report.Metrics.MeanDifference.String())
	baseRat, ok1 := new(big.Rat).SetString(baseExact)
	varRat, ok2 := new(big.Rat).SetString(varExact)
	if !ok1 || !ok2 {
		return "", errExperimentEvidence
	}
	zero := new(big.Rat)
	low, lowText := zero, "0"
	high, highText := zero, "0"
	for _, item := range []struct {
		v *big.Rat
		t string
	}{{baseRat, baseExact}, {varRat, varExact}} {
		if item.v.Cmp(low) < 0 {
			low, lowText = item.v, item.t
		}
		if item.v.Cmp(high) > 0 {
			high, highText = item.v, item.t
		}
	}
	const left, top, width, height = 124, 72, 360, 320
	span := new(big.Rat).Sub(high, low)
	var normalized big.Rat
	yPos := func(value *big.Rat) float64 {
		if span.Sign() == 0 {
			return float64(top) + float64(height)/2
		}
		normalized.Sub(value, low)
		normalized.Quo(&normalized, span)
		fraction, _ := normalized.Float64()
		return float64(top+height) - fraction*float64(height)
	}
	yZero := yPos(zero)
	yBase := yPos(baseRat)
	yVar := yPos(varRat)

	var out strings.Builder
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 570 582" width="570" height="582" role="img" aria-labelledby="plot-title plot-desc">`)
	out.WriteString(`<title id="plot-title">基线与方案均值柱状对比图</title><desc id="plot-desc">并列展示基线均值与方案均值，标注精确数值、平均差及数据来源摘要。</desc>`)
	writePlotMetadata(&out, experimentBarPlotRevision, report)
	fmt.Fprintf(&out, `<rect width="570" height="582" fill="#fff"/><g font-family="sans-serif" fill="#172920"><text x="124" y="32" font-size="20" font-weight="bold">基线与方案均值柱状对比图</text><text x="124" y="55" font-size="13">%d 行参与计算 · %d 行因缺失跳过</text>`, len(points), skipped)
	fmt.Fprintf(&out, `<rect x="%d" y="%d" width="%d" height="%d" fill="#f5f8f6" stroke="#a6bbb2"/>`, left, top, width, height)
	fmt.Fprintf(&out, `<line x1="%d" y1="%.2f" x2="%d" y2="%.2f" stroke="#556c63" stroke-dasharray="6 4"/>`, left, yZero, left+width, yZero)

	lowLabel, highLabel := shortPlotLabel(low, lowText), shortPlotLabel(high, highText)
	if span.Sign() != 0 && lowLabel == highLabel {
		lowLabel, highLabel = "下界", "上界"
	}
	fmt.Fprintf(&out, `<text x="115" y="%.2f" text-anchor="end" font-size="12"><title>%s</title>%s</text>`, yPos(low)+4, lowText, lowLabel)
	if span.Sign() != 0 {
		fmt.Fprintf(&out, `<text x="115" y="%.2f" text-anchor="end" font-size="12"><title>%s</title>%s</text>`, yPos(high)+4, highText, highLabel)
		if low.Sign() < 0 && high.Sign() > 0 {
			fmt.Fprintf(&out, `<text x="115" y="%.2f" text-anchor="end" font-size="12">0</text>`, yZero+4)
		}
	}
	out.WriteString(`<text transform="translate(24 232) rotate(-90)" text-anchor="middle" font-size="15">均值</text></g>`)

	drawBar := func(x float64, yVal float64, val *big.Rat, exact, label, color, series string) {
		const barW = 92.0
		barTop := yVal
		barH := yZero - yVal
		if barH < 0 {
			barTop = yZero
			barH = -barH
		}
		if barH < 2 {
			barH = 2
			barTop = yZero - 1
		}
		fmt.Fprintf(&out, `<rect x="%.2f" y="%.2f" width="%.2f" height="%.2f" rx="3" fill="%s" data-series="%s"><title>%s：%s</title></rect>`,
			x, barTop, barW, barH, color, series, label, exact)
		valLabel := shortPlotLabel(val, exact)
		textY := barTop - 8
		if val.Sign() < 0 {
			textY = barTop + barH + 15
		}
		if textY < float64(top)+14 {
			textY = float64(top) + 14
		}
		if textY > float64(top+height)-6 {
			textY = float64(top+height) - 6
		}
		fmt.Fprintf(&out, `<text x="%.2f" y="%.2f" text-anchor="middle" font-family="sans-serif" font-size="12" font-weight="bold" fill="#172920"><title>%s</title>%s</text>`,
			x+barW/2, textY, exact, valLabel)
		fmt.Fprintf(&out, `<text x="%.2f" y="%d" text-anchor="middle" font-family="sans-serif" font-size="14" fill="#172920">%s</text>`,
			x+barW/2, top+height+26, label)
	}
	drawBar(184, yBase, baseRat, baseExact, "基线均值", "#4b6b64", "baselineMean")
	drawBar(332, yVar, varRat, varExact, "方案均值", "#08685a", "variantMean")

	out.WriteString(`<g font-family="sans-serif" fill="#172920">`)
	fmt.Fprintf(&out, `<text x="124" y="458" font-size="13" font-weight="bold">平均差（方案 − 基线）：<tspan font-family="monospace">%s</tspan></text>`, diffExact)
	if report.Input.VersionID != "" {
		out.WriteString(`<text x="124" y="492" font-size="11">来源版本 `)
		_ = xml.EscapeText(&out, []byte(report.Input.VersionID))
		out.WriteString(`</text>`)
	}
	fmt.Fprintf(&out, `<text x="124" y="520" font-size="11">来源 SHA-256</text><text x="124" y="538" font-family="monospace" font-size="10">%s</text></g></svg>`, report.Input.SHA256)
	return out.String(), nil
}

func renderExperimentLinePlot(ctx context.Context, report experimentComparisonReport, source string) (string, error) {
	points, skipped, low, high, lowText, highText, err := scanExperimentPoints(ctx, report, source)
	if err != nil {
		return "", err
	}
	const left, top, width, height = 124, 72, 360, 340
	span := new(big.Rat).Sub(high, low)
	var normalized big.Rat
	yPos := func(value *big.Rat) float64 {
		if span.Sign() == 0 {
			return float64(top) + float64(height)/2
		}
		normalized.Sub(value, low)
		normalized.Quo(&normalized, span)
		fraction, _ := normalized.Float64()
		return float64(top+height) - fraction*float64(height)
	}
	xPos := func(index int) float64 {
		if len(points) == 1 {
			return float64(left) + float64(width)/2
		}
		return float64(left) + (float64(index)/float64(len(points)-1))*float64(width)
	}

	var out strings.Builder
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 570 582" width="570" height="582" role="img" aria-labelledby="plot-title plot-desc">`)
	out.WriteString(`<title id="plot-title">基线与方案趋势折线对比图</title><desc id="plot-desc">按 CSV 原始行号顺序绘制基线与方案双折线趋势对比，附坐标范围与来源摘要。</desc>`)
	writePlotMetadata(&out, experimentLinePlotRevision, report)
	fmt.Fprintf(&out, `<rect width="570" height="582" fill="#fff"/><g font-family="sans-serif" fill="#172920"><text x="124" y="32" font-size="20" font-weight="bold">基线与方案趋势折线对比图</text><text x="124" y="55" font-size="13">%d 行参与计算 · %d 行因缺失跳过</text>`, len(points), skipped)
	out.WriteString(`<g font-size="12"><line x1="364" y1="51" x2="386" y2="51" stroke="#4b6b64" stroke-width="2.5"/><text x="392" y="55">基线</text><line x1="432" y1="51" x2="454" y2="51" stroke="#08685a" stroke-width="2.5"/><text x="460" y="55">方案</text></g>`)
	fmt.Fprintf(&out, `<rect x="%d" y="%d" width="%d" height="%d" fill="#f5f8f6" stroke="#a6bbb2"/>`, left, top, width, height)

	lowLabel, highLabel := shortPlotLabel(low, lowText), shortPlotLabel(high, highText)
	if span.Sign() != 0 && lowLabel == highLabel {
		lowLabel, highLabel = "下界", "上界"
	}
	fmt.Fprintf(&out, `<text x="115" y="%.2f" text-anchor="end" font-size="12"><title>%s</title>%s</text>`, yPos(low)+4, lowText, lowLabel)
	if span.Sign() != 0 {
		fmt.Fprintf(&out, `<text x="115" y="%.2f" text-anchor="end" font-size="12"><title>%s</title>%s</text>`, yPos(high)+4, highText, highLabel)
	}
	fmt.Fprintf(&out, `<text x="%.2f" y="%d" text-anchor="middle" font-size="12">第 %d 行</text>`, xPos(0), top+height+20, points[0].row.Line)
	if len(points) >= 3 {
		mid := len(points) / 2
		fmt.Fprintf(&out, `<text x="%.2f" y="%d" text-anchor="middle" font-size="12">第 %d 行</text>`, xPos(mid), top+height+20, points[mid].row.Line)
	}
	if len(points) >= 2 {
		last := len(points) - 1
		fmt.Fprintf(&out, `<text x="%.2f" y="%d" text-anchor="middle" font-size="12">第 %d 行</text>`, xPos(last), top+height+20, points[last].row.Line)
	}
	out.WriteString(`<text x="304" y="458" text-anchor="middle" font-size="14">CSV 原始行号</text><text transform="translate(24 242) rotate(-90)" text-anchor="middle" font-size="15">指标数值</text></g>`)

	var basePoly, varPoly strings.Builder
	for i, pt := range points {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if i > 0 {
			basePoly.WriteByte(' ')
			varPoly.WriteByte(' ')
		}
		x := xPos(i)
		fmt.Fprintf(&basePoly, "%.2f,%.2f", x, yPos(pt.baseline))
		fmt.Fprintf(&varPoly, "%.2f,%.2f", x, yPos(pt.variant))
	}
	fmt.Fprintf(&out, `<polyline fill="none" stroke="#4b6b64" stroke-width="2" data-series="baseline" points="%s"/>`, basePoly.String())
	fmt.Fprintf(&out, `<polyline fill="none" stroke="#08685a" stroke-width="2" data-series="variant" points="%s"/>`, varPoly.String())

	if len(points) <= 1000 {
		out.WriteString(`<g fill="#4b6b64">`)
		for i, pt := range points {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			fmt.Fprintf(&out, `<circle cx="%.2f" cy="%.2f" r="2.8" data-series="baseline" data-line="%d"><title>CSV 第 %d 行 · 基线 %s</title></circle>`,
				xPos(i), yPos(pt.baseline), pt.row.Line, pt.row.Line, pt.row.Baseline)
		}
		out.WriteString(`</g><g fill="#08685a">`)
		for i, pt := range points {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			fmt.Fprintf(&out, `<circle cx="%.2f" cy="%.2f" r="2.8" data-series="variant" data-line="%d"><title>CSV 第 %d 行 · 方案 %s</title></circle>`,
				xPos(i), yPos(pt.variant), pt.row.Line, pt.row.Line, pt.row.Variant)
		}
		out.WriteString(`</g>`)
	}

	out.WriteString(`<g font-family="sans-serif" fill="#172920">`)
	fmt.Fprintf(&out, `<text x="124" y="490" font-size="12">坐标范围：%s 至 %s（行号 %d 至 %d）</text>`, lowLabel, highLabel, points[0].row.Line, points[len(points)-1].row.Line)
	if report.Input.VersionID != "" {
		out.WriteString(`<text x="124" y="514" font-size="11">来源版本 `)
		_ = xml.EscapeText(&out, []byte(report.Input.VersionID))
		out.WriteString(`</text>`)
	}
	fmt.Fprintf(&out, `<text x="124" y="538" font-size="11">来源 SHA-256</text><text x="124" y="556" font-family="monospace" font-size="10">%s</text></g></svg>`, report.Input.SHA256)
	return out.String(), nil
}

func renderExperimentChart(ctx context.Context, report experimentComparisonReport, source, chart string) (string, error) {
	switch chart {
	case "", "scatter":
		return renderExperimentPlot(ctx, report, source)
	case "bar":
		return renderExperimentBarPlot(ctx, report, source)
	case "line":
		return renderExperimentLinePlot(ctx, report, source)
	default:
		return "", errExperimentEvidence
	}
}

func (api researchTasks) comparisonPlot(w http.ResponseWriter, r *http.Request) {
	chart := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("chart")))
	filename := "experiment-comparison.svg"
	switch chart {
	case "", "scatter":
		chart = "scatter"
	case "bar":
		filename = "experiment-comparison-bar.svg"
	case "line":
		filename = "experiment-comparison-line.svg"
	default:
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "图型参数仅支持 scatter、bar 或 line。")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	report, source, err := api.store.readExperimentEvidence(ctx, r.PathValue("id"), r.PathValue("taskId"))
	if err != nil {
		writeExperimentEvidenceError(w, err)
		return
	}
	plot, err := renderExperimentChart(ctx, report, source, chart)
	if err != nil {
		writeExperimentEvidenceError(w, errExperimentEvidence)
		return
	}
	w.Header().Set("X-Source-SHA256", report.Input.SHA256)
	w.Header().Set("X-Source-Version-ID", report.Input.VersionID)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
	writeTextAttachment(w, r, filename, "image/svg+xml; charset=utf-8", plot)
}
