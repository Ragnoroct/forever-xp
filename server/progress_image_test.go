package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func chartFixtureEntry(owner, name string, level, xp int) rosterEntry {
	return rosterEntry{User: owner, Name: name, Primary: true, xpSnapshot: xpSnapshot{SavedAt: 1, Level: level, XP: xp, MaxXP: 100}}
}

func chartFixture() []rosterEntry {
	return []rosterEntry{
		chartFixtureEntry("rowan", "Rowan Ash", 27, 60),
		chartFixtureEntry("iris", "Iris Flint", 24, 20),
		chartFixtureEntry("vela", "Vela Stone", 23, 80),
		chartFixtureEntry("thane", "Thane Moss", 23, 10),
		chartFixtureEntry("mira", "Mira Ember", 22, 20),
	}
}

func TestProgressGraphicShowsTheFullSoloChart(t *testing.T) {
	const name = "Alderwood Frost"
	row := chartFixtureEntry("alderwood", name, 26, 0)
	row.MaxXP = 0
	chart := prepareLevelChart([]rosterEntry{row})
	if lower, upper := chart.rangeBounds(); lower != 260 || upper != 280 || chart.maxLevel != 280 {
		t.Fatalf("solo range = %v–%v with axis ending at %v", lower, upper, chart.maxLevel)
	}
	graphic, err := chart.graphic()
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(graphic))
	if err != nil {
		t.Fatal(err)
	}
	typeface, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(typeface, &opentype.FaceOptions{Size: 33, DPI: 72})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()

	// Compare the full name and difference cells with independently rendered text.
	for _, label := range []struct {
		value string
		x     int
		tint  uint8
	}{
		{name, 34, 225},
		{"0 lvl", 910 - font.MeasureString(face, "0 lvl").Ceil(), 187},
	} {
		cell := image.Rect(label.x, 212, label.x+font.MeasureString(face, label.value).Ceil(), 257)
		expected := image.NewRGBA(cell)
		draw.Draw(expected, cell, image.NewUniform(color.Gray{Y: 30}), image.Point{}, draw.Src)
		text := font.Drawer{Dst: expected, Src: image.NewUniform(color.Gray{Y: label.tint}), Face: face, Dot: fixed.P(label.x, 246)}
		text.DrawString(label.value)
		for y := cell.Min.Y; y < cell.Max.Y; y++ {
			for x := cell.Min.X; x < cell.Max.X; x++ {
				if color.RGBAModel.Convert(img.At(x, y)) != expected.RGBAAt(x, y) {
					t.Fatalf("solo chart cell differs from %q at (%d, %d)", label.value, x, y)
				}
			}
		}
	}
	if color.RGBAModel.Convert(img.At(650, 176)) != (color.RGBA{154, 206, 173, 255}) ||
		color.RGBAModel.Convert(img.At(735, 184)) != (color.RGBA{237, 199, 129, 255}) {
		t.Fatal("solo chart is missing its two-level range guide")
	}

	wordWidth := font.MeasureString(face, "Alderwood").Ceil()
	if lines := wrapGraphicLabel(face, name, wordWidth); len(lines) != 2 || lines[0] != "Alderwood" || lines[1] != "Frost" {
		t.Fatalf("word wrapping returned %q", lines)
	}
	longWord := strings.Repeat("É", 60)
	lines := wrapGraphicLabel(face, longWord, wordWidth)
	if strings.Join(lines, "") != longWord {
		t.Fatalf("long word changed after wrapping: %q", lines)
	}
	for _, line := range lines {
		if font.MeasureString(face, line).Ceil() > wordWidth {
			t.Fatalf("line exceeds its available width: %q", line)
		}
	}
}

func TestProgressGraphicUsesGrayOutsideTheRangeGuide(t *testing.T) {
	chart := prepareLevelChart(chartFixture())
	graphic, err := chart.graphic()
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(graphic))
	if err != nil {
		t.Fatal(err)
	}
	if want := image.Rect(0, 0, 944, 582); img.Bounds() != want {
		t.Fatalf("chart bounds = %v, want %v", img.Bounds(), want)
	}
	verifyColor := func(x, y int, want color.RGBA) {
		t.Helper()
		if got := color.RGBAModel.Convert(img.At(x, y)); got != want {
			t.Errorf("pixel (%d, %d) = %v, want %v", x, y, got, want)
		}
	}
	green := color.RGBA{154, 206, 173, 255}
	yellow := color.RGBA{237, 199, 129, 255}
	verifyColor(450, 176, green)
	verifyColor(385, 184, yellow)
	verifyColor(506, 184, yellow)
	verifyColor(670, 176, color.RGBA{30, 30, 30, 255})    // Beyond the range bar.
	verifyColor(433, 320, color.RGBA{61, 61, 61, 255})    // Level 23 grid line.
	verifyColor(482, 374, color.RGBA{187, 187, 187, 255}) // A fractional-level dot.
	verifyColor(455, 374, color.RGBA{30, 30, 30, 255})    // Clear space before the dot.
	verifyColor(711, 514, color.RGBA{187, 187, 187, 255}) // A dot outside the range.
	for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
		for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
			pixel := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			if pixel.R != pixel.G || pixel.G != pixel.B {
				if pixel != green && pixel != yellow {
					t.Fatalf("unexpected color at (%d, %d): %v", x, y, pixel)
				}
			}
		}
	}

	if graphic, err := prepareLevelChart([]rosterEntry{{User: "waiting", Primary: true}}).graphic(); err != nil || len(graphic) != 0 {
		t.Fatalf("chart for unsaved row = %d bytes, err %v", len(graphic), err)
	}
}

func TestLevelChartUsesLowestPrimary(t *testing.T) {
	rows := chartFixture()
	alt := chartFixtureEntry("vela", "Lower Alt", 10, 0)
	alt.Primary = false
	rows = append(rows, alt)
	chart := prepareLevelChart(rows)
	if lower, upper := chart.rangeBounds(); lower != 222 || upper != 242 {
		t.Errorf("range = %v, %v", lower, upper)
	}
	for _, tc := range []struct {
		level float64
		want  string
	}{
		{222, "0 lvl"},
		{232, "+1 lvl"},
		{238, "+1.6 lvl"},
		{240, "+1.8 lvl"},
		{242, "+2 lvl"},
		{276, "+5.4 lvl"},
	} {
		if got := chart.differenceLabel(levelChartRow{level: tc.level}); got != tc.want {
			t.Errorf("difference to %.1f = %q, want %q", tc.level/10, got, tc.want)
		}
	}
	chart = prepareLevelChart([]rosterEntry{alt, {Name: "Pending primary", Primary: true}})
	if lower, upper := chart.rangeBounds(); lower != 100 || upper != 120 {
		t.Errorf("range while the primary is pending = %v–%v", lower, upper)
	}
}

func TestLevelChartRangeUsesXPBeforeRounding(t *testing.T) {
	rows := []rosterEntry{
		chartFixtureEntry("you", "You", 22, 96),
		chartFixtureEntry("peer", "Peer", 25, 0),
	}
	chart := prepareLevelChart(rows)
	_, upper := chart.rangeBounds()
	if chart.anchor.levelLabel() != "22.96" || upper >= 250 {
		t.Fatalf("range for level %s stopped at %.2f", chart.anchor.levelLabel(), upper/10)
	}
}

func TestLevelChartRangeExclusionKeepsSavedDots(t *testing.T) {
	rows := []rosterEntry{
		chartFixtureEntry("first", "Low", 10, 50),
		chartFixtureEntry("second", "Main", 14, 25),
		chartFixtureEntry("third", "High", 16, 50),
	}
	rows[0].ExcludeFromLevelRange = true
	muted := color.RGBA{187, 187, 187, 255}
	background := color.RGBA{30, 30, 30, 255}
	green := color.RGBA{154, 206, 173, 255}
	pixel := func(chart levelChart, x, y int) color.Color {
		t.Helper()
		graphic, err := chart.graphic()
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(graphic))
		if err != nil {
			t.Fatal(err)
		}
		return color.RGBAModel.Convert(img.At(x, y))
	}

	chart := prepareLevelChart(rows)
	lower, upper := chart.rangeBounds()
	if lower != 142.5 || upper != 162.5 || chart.minLevel != 100 || chart.rows[0].XP != 50 ||
		chart.differenceLabel(chart.rows[0]) != "−3.8 lvl" {
		t.Fatalf("range %v–%v, axis minimum %v, excluded row %+v with difference %s",
			lower, upper, chart.minLevel, chart.rows[0], chart.differenceLabel(chart.rows[0]))
	}
	if pixel(chart, 399, 234) != muted || pixel(chart, 620, 176) != green || pixel(chart, 399, 176) != background {
		t.Fatal("the low dot and eligible range must both be visible")
	}

	rows[1].ExcludeFromLevelRange = true
	rows[2].Primary = false
	chart = prepareLevelChart(rows)
	if lower, upper := chart.rangeBounds(); lower != 165 || upper != 185 {
		t.Fatalf("range with only an eligible alt = %v–%v", lower, upper)
	}

	rows[2].ExcludeFromLevelRange = true
	chart = prepareLevelChart(rows)
	if chart.anchor.SavedAt != 0 || chart.differenceLabel(chart.rows[0]) != "—" ||
		pixel(chart, 399, 234) != muted || pixel(chart, 620, 176) != background {
		t.Fatal("an all-excluded chart must show saved dots without a reference or range")
	}
}

func TestChartLevelRounding(t *testing.T) {
	for _, tc := range []struct {
		xp, maxXP int
		want      string
	}{
		{149, 1000, "22.1"},
		{150, 1000, "22.2"},
		{950, 1000, "23.0"},
		{0, 0, "22.0"},
	} {
		x := xpSnapshot{Level: 22, XP: tc.xp, MaxXP: tc.maxXP}
		if got := chartLevel(levelTenths(x)); got != tc.want {
			t.Errorf("level 22 with %d/%d XP = %s, want %s", tc.xp, tc.maxXP, got, tc.want)
		}
	}
}
