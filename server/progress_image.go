package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const progressImageName = "forever-xp.png"

func (chart levelChart) graphic() ([]byte, error) {
	if chart.saved == 0 {
		return nil, nil
	}

	const width, margin, rowHeight = 944, 34, 70
	const minLevelRight, maxLevelRight, plotRight = 329, 435, 735
	const headerY, scaleY, bandY, tableY = 106, 151, 173, 198
	const headingSize, rowSize, labelSize = 48, 33, 28
	const lineHeight, columnGap = 40, 16

	typeface, err := opentype.Parse(goregular.TTF)
	if err != nil {
		return nil, err
	}
	faces := make(map[int]font.Face)
	for _, size := range []int{headingSize, rowSize, labelSize} {
		face, err := opentype.NewFace(typeface, &opentype.FaceOptions{Size: float64(size), DPI: 72})
		if err != nil {
			return nil, err
		}
		defer face.Close()
		faces[size] = face
	}

	widthOf := func(size int, value string) int {
		return font.MeasureString(faces[size], value).Ceil()
	}
	type rowLabels struct {
		name, value string
		lines       []string
		height      int
	}
	labels := make([]rowLabels, len(chart.rows))
	levelRight := minLevelRight
	for i, row := range chart.rows {
		name := row.Name
		if !row.Primary {
			name += " · Alt"
		}
		value := "—"
		if row.SavedAt != 0 {
			value = row.levelLabel()
		}
		labels[i] = rowLabels{name: name, value: value}
		levelRight = max(levelRight, margin+widthOf(rowSize, name)+columnGap+widthOf(rowSize, value))
	}
	levelRight = min(levelRight, maxLevelRight)
	plotLeft := levelRight + 44
	lastRowY := tableY
	for i := range labels {
		row := &labels[i]
		nameSpace := levelRight - widthOf(rowSize, row.value) - margin - columnGap
		row.lines = wrapGraphicLabel(faces[rowSize], row.name, nameSpace)
		row.height = rowHeight + max(0, len(row.lines)-1)*lineHeight
		lastRowY += row.height
	}
	height := lastRowY + 34
	if chart.more > 0 {
		height += 48
	}
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	background := color.Gray{Y: 30}
	ink := color.Gray{Y: 225}
	muted := color.Gray{Y: 187}
	rule := color.Gray{Y: 61}
	green := color.RGBA{154, 206, 173, 255}
	yellow := color.RGBA{237, 199, 129, 255}
	fill := func(rect image.Rectangle, tint color.Color) {
		draw.Draw(canvas, rect, image.NewUniform(tint), image.Point{}, draw.Src)
	}
	fill(canvas.Bounds(), background)

	levelX := func(level float64) int {
		if chart.minLevel == chart.maxLevel {
			return (plotLeft + plotRight) / 2
		}
		return plotLeft + int(math.Round(float64(plotRight-plotLeft)*(level-chart.minLevel)/(chart.maxLevel-chart.minLevel)))
	}
	drawer := font.Drawer{Dst: canvas}
	label := func(size int, tint color.Color, value string, x, y int) {
		drawer.Src, drawer.Face, drawer.Dot = image.NewUniform(tint), faces[size], fixed.P(x, y)
		drawer.DrawString(value)
	}
	axisLevels := (chart.maxLevel - chart.minLevel) / 10
	gridStep := math.Max(1, math.Ceil(axisLevels/72))
	tickSpace := widthOf(labelSize, fmt.Sprintf("%.0f", chart.maxLevel/10)) + 12
	labelIntervals := max(1, min(8, (plotRight-plotLeft)/tickSpace))
	labelStep := math.Max(gridStep, math.Ceil(axisLevels/float64(labelIntervals)))
	gridWidth := 2
	if axisLevels > 24 {
		gridWidth = 1
	}
	for i := 0.0; i <= axisLevels/gridStep; i++ {
		x := levelX(chart.minLevel + 10*i*gridStep)
		fill(image.Rect(x, scaleY+12, x+gridWidth, lastRowY), rule)
	}
	for i := 0.0; i <= axisLevels/labelStep; i++ {
		level := chart.minLevel + 10*i*labelStep
		x := levelX(level)
		value := fmt.Sprintf("%.0f", level/10)
		label(labelSize, muted, value, x-widthOf(labelSize, value)/2, scaleY)
	}
	rowRule := func(y int) {
		fill(image.Rect(margin, y, width-margin, y+2), rule)
	}
	rowBottom := tableY
	rowRule(rowBottom)
	for _, row := range labels {
		rowBottom += row.height
		rowRule(rowBottom)
	}

	if chart.anchor.SavedAt != 0 {
		lower, upper := chart.rangeBounds()
		left, right := levelX(lower), levelX(upper)
		fill(image.Rect(left, bandY, right+1, bandY+10), green)
		for _, x := range []int{left, right} {
			for y := bandY + 10; y < lastRowY; y += 12 {
				fill(image.Rect(x-1, y, x+2, min(y+5, lastRowY)), yellow)
			}
		}
	}
	label(headingSize, ink, "Party levels", margin, 74)
	fill(image.Rect(margin, headerY, width-margin, headerY+2), rule)
	label(labelSize, muted, "Character", margin, scaleY)
	label(labelSize, muted, "Level", levelRight-widthOf(labelSize, "Level"), scaleY)
	caption := "No reference level"
	if chart.anchor.SavedAt != 0 {
		caption = "2-level range from lowest eligible save"
		if chart.anchor.Primary {
			caption = "2-level range from lowest eligible primary"
		}
	}
	const column = "Difference"
	label(labelSize, muted, caption, width-margin-widthOf(labelSize, caption), 74)
	label(labelSize, muted, column, width-margin-widthOf(labelSize, column), scaleY)

	rowTop := tableY
	for index, row := range chart.rows {
		text := labels[index]
		y := rowTop + text.height/2 + 1
		rowTop += text.height
		comparison := chart.differenceLabel(row)
		if row.SavedAt == 0 && !row.IgnoreLevelGap {
			comparison = "Waiting"
		}
		if row.SavedAt != 0 {
			x := levelX(row.level)
			const radius = 8
			for dy := -radius; dy <= radius; dy++ {
				dx := int(math.Sqrt(float64(radius*radius - dy*dy)))
				fill(image.Rect(x-dx, y+dy, x+dx+1, y+dy+1), muted)
			}
		}
		firstLine := y + 12 - (len(text.lines)-1)*lineHeight/2
		for i, line := range text.lines {
			label(rowSize, ink, line, margin, firstLine+i*lineHeight)
		}
		label(rowSize, ink, text.value, levelRight-widthOf(rowSize, text.value), y+12)
		label(rowSize, muted, comparison, width-margin-widthOf(rowSize, comparison), y+12)
	}
	if chart.more > 0 {
		label(rowSize, muted, fmt.Sprintf("+%d more linked characters", chart.more), margin, height-32)
	}

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, canvas); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func wrapGraphicLabel(face font.Face, name string, width int) []string {
	var lines []string
	for rest := strings.TrimSpace(name); rest != ""; {
		if font.MeasureString(face, rest).Ceil() <= width {
			return append(lines, rest)
		}
		fit, wordEnd := 0, 0
		for i, character := range rest {
			if font.MeasureString(face, rest[:i]).Ceil() > width {
				break
			}
			fit = i
			if unicode.IsSpace(character) {
				wordEnd = i
			}
		}
		if wordEnd > 0 {
			fit = wordEnd
		}
		if fit == 0 {
			_, fit = utf8.DecodeRuneInString(rest)
		}
		lines = append(lines, strings.TrimRightFunc(rest[:fit], unicode.IsSpace))
		rest = strings.TrimLeftFunc(rest[fit:], unicode.IsSpace)
	}
	return lines
}

func progressImageFile(pngData []byte) []*discordgo.File {
	if len(pngData) == 0 {
		return nil
	}
	return []*discordgo.File{{Name: progressImageName, ContentType: "image/png", Reader: bytes.NewReader(pngData)}}
}

func progressImageAttachments(pngData []byte) *[]*discordgo.MessageAttachment {
	attachments := []*discordgo.MessageAttachment{}
	if len(pngData) != 0 {
		// The upload placeholder retains the new file and replaces the old image.
		attachments = append(attachments, &discordgo.MessageAttachment{ID: "0", Filename: progressImageName})
	}
	return &attachments
}
