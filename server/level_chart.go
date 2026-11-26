package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const partyLevelRange = 20 // 2.0 levels in tenths.

type levelChartRow struct {
	rosterEntry
	level float64
}

type levelChart struct {
	rows               []levelChartRow
	anchor             levelChartRow
	minLevel, maxLevel float64
	more, saved        int
}

func prepareLevelChart(entries []rosterEntry) levelChart {
	var chart levelChart
	var lowest, highest levelChartRow
	for _, entry := range entries {
		row := levelChartRow{rosterEntry: entry}
		if entry.SavedAt != 0 {
			row.level = levelTenths(entry.xpSnapshot)
			if chart.saved == 0 || row.level < chart.minLevel {
				chart.minLevel = row.level
			}
			chart.maxLevel = max(chart.maxLevel, row.level)
			chart.saved++
		}
		chart.rows = append(chart.rows, row)
		if row.SavedAt == 0 || row.excludesFromRange() {
			continue
		}
		if chart.anchor.SavedAt == 0 || row.level < chart.anchor.level {
			chart.anchor = row
		}
		if row.Primary {
			if lowest.SavedAt == 0 || row.level < lowest.level {
				lowest = row
			}
			if highest.SavedAt == 0 || row.level > highest.level {
				highest = row
			}
		}
	}

	if lowest.SavedAt != 0 {
		chart.anchor = lowest
	}
	if chart.anchor.SavedAt != 0 {
		_, upper := chart.rangeBounds()
		chart.maxLevel = max(chart.maxLevel, upper)
	}
	chart.minLevel = 10 * math.Floor(chart.minLevel/10)
	chart.maxLevel = max(chart.minLevel+10, 10*math.Ceil(chart.maxLevel/10))

	const maxRows = 18
	if len(chart.rows) > maxRows {
		// Keep the reference row and highest primary visible in a long roster.
		priority := func(row levelChartRow) int {
			switch {
			case row.SavedAt != 0 && row.User == chart.anchor.User && row.CharacterID == chart.anchor.CharacterID,
				row.Primary && !row.excludesFromRange() && row.SavedAt != 0 && row.User == highest.User:
				return 0
			case row.Primary:
				return 1
			default:
				return 2
			}
		}
		sort.SliceStable(chart.rows, func(i, j int) bool { return priority(chart.rows[i]) < priority(chart.rows[j]) })
		chart.more = len(chart.rows) - maxRows
		chart.rows = chart.rows[:maxRows]
	}
	sort.SliceStable(chart.rows, func(i, j int) bool {
		a, b := chart.rows[i], chart.rows[j]
		if (a.SavedAt == 0) != (b.SavedAt == 0) {
			return a.SavedAt != 0
		}
		return a.level < b.level
	})
	return chart
}

func (chart levelChart) rangeBounds() (lower, upper float64) {
	return chart.anchor.level, chart.anchor.level + partyLevelRange
}

func (chart levelChart) differenceLabel(row levelChartRow) string {
	if chart.anchor.SavedAt == 0 || row.IgnoreLevelGap {
		return "—"
	}
	delta := math.Round(row.level - chart.anchor.level)
	if delta == 0 {
		return "0 lvl"
	}
	sign := "+"
	if delta < 0 {
		sign = "−"
	}
	return sign + strings.TrimSuffix(chartLevel(math.Abs(delta)), ".0") + " lvl"
}

func levelTenths(snapshot xpSnapshot) float64 {
	level := 10 * float64(snapshot.Level)
	if snapshot.MaxXP > 0 {
		level += 10 * float64(snapshot.XP) / float64(snapshot.MaxXP)
	}
	return level
}

func chartLevel(tenths float64) string {
	return fmt.Sprintf("%.1f", math.Round(tenths)/10)
}

func (row levelChartRow) levelLabel() string {
	next := 10 * (float64(row.Level) + 1)
	if row.level < next && math.Round(row.level) >= next {
		return fmt.Sprintf("%.2f", math.Floor(row.level*10)/100)
	}
	return chartLevel(row.level)
}
