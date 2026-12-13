package core

import "time"

const (
	TrickplayMaxDuration     = 24 * time.Hour
	TrickplayDefaultInterval = 10 * time.Second
	TrickplayDefaultWidth    = 320
	TrickplayMaxCells        = 100000
)

// TrickplayGrid describes the addressable cells and their packing into sheets.
type TrickplayGrid struct {
	Cells, Sheets, CellsPerSheet int
}

func NewTrickplayGrid(duration, interval time.Duration, cellsPerSheet int) TrickplayGrid {
	if duration <= 0 || duration > TrickplayMaxDuration || interval <= 0 {
		return TrickplayGrid{}
	}
	count := (duration-1)/interval + 1
	if count > TrickplayMaxCells {
		return TrickplayGrid{}
	}
	return PackTrickplayGrid(int(count), cellsPerSheet)
}

func PackTrickplayGrid(cells, cellsPerSheet int) TrickplayGrid {
	if cells <= 0 || cells > TrickplayMaxCells || cellsPerSheet <= 0 {
		return TrickplayGrid{}
	}
	return TrickplayGrid{Cells: cells, Sheets: (cells-1)/cellsPerSheet + 1, CellsPerSheet: cellsPerSheet}
}

// Window returns the first cell and real cell count for a sheet, excluding padding.
func (g TrickplayGrid) Window(sheet int) (start, count int) {
	if sheet < 0 || sheet >= g.Sheets {
		return 0, 0
	}
	start = sheet * g.CellsPerSheet
	return start, min(g.CellsPerSheet, g.Cells-start)
}
