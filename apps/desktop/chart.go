package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/egoist/mygo/ui"
)

func candleChart(bars []engine.Candle, up, down ui.Color) func(*ui.Painter, ui.Rect) {
	return drawCandles(bars, up, down, true, nil)
}

func drawCandles(bars []engine.Candle, up, down ui.Color, volume bool, overlays []priceOverlay) func(*ui.Painter, ui.Rect) {
	return func(p *ui.Painter, r ui.Rect) {
		if len(bars) == 0 || r.W < 200 || r.H < 100 {
			return
		}
		left, right := r.X+14, r.X+r.W-95
		top, bottom := r.Y+18, r.Y+r.H-48
		priceFloor := bottom
		if volume {
			priceFloor = top + (bottom-top)*0.77
		}
		low, high, maxVolume := math.Inf(1), math.Inf(-1), 0.0
		for _, bar := range bars {
			low, high, maxVolume = min(low, bar.Low), max(high, bar.High), max(maxVolume, bar.Volume)
		}

		for _, layer := range overlays {
			for _, point := range layer.points {
				if point != nil {
					low, high = min(low, *point), max(high, *point)
				}
			}
		}
		margin := max((high-low)*0.06, high*0.00001)
		low, high = low-margin, high+margin
		y := func(price float64) float32 { return top + (priceFloor-top)*float32((high-price)/(high-low)) }
		for i := range 6 {
			price := high - (high-low)*float64(i)/5
			level := y(price)
			p.Line(left, level, right, level, 1, border)
			p.Text(right+9, level+3, formatPrice(price), 11, muted)
		}
		p.Line(left, bottom, right, bottom, 1, border)
		step := (right - left) / float32(len(bars))
		barWidth := max(1, min(14, step*.66))
		for i, bar := range bars {
			x := left + (float32(i)+.5)*step
			direction := up
			if bar.Close < bar.Open {
				direction = down
			}
			p.Line(x, y(bar.High), x, y(bar.Low), 1, direction)
			open, close := y(bar.Open), y(bar.Close)
			p.Fill(ui.Rect{X: x - barWidth/2, Y: min(open, close), W: barWidth, H: max(1, float32(math.Abs(float64(open-close))))}, direction, 0)
			if volume && maxVolume > 0 {
				h := float32(bar.Volume/maxVolume) * (bottom - priceFloor - 6)
				volumeColor := direction
				volumeColor.A = 110
				p.Fill(ui.Rect{X: x - barWidth/2, Y: bottom - h, W: barWidth, H: h}, volumeColor, 0)
			}
		}
		for _, layer := range overlays {
			for i := 1; i < len(layer.points); i++ {
				previous, current := layer.points[i-1], layer.points[i]
				if previous == nil || current == nil {
					continue
				}
				x := left + (float32(i)+.5)*step
				p.Line(x-step, y(*previous), x, y(*current), 1.15, layer.color)
			}
		}

		for i := range 4 {
			index := i * (len(bars) - 1) / 3
			stamp := time.UnixMilli(bars[index].Timestamp).UTC().Format("Jan 02 15:04")
			x := min(right-80, left+(float32(index)+.5)*step)
			p.Text(x, bottom+25, stamp, 11, muted)
		}
	}
}

func formatPrice(price float64) string {
	if math.Abs(price) < 1 && price != 0 {
		return fmt.Sprintf("%.7g", price)
	}
	return fmt.Sprintf("%.2f", price)
}

func equityChart(points []engine.Equity) func(*ui.Painter, ui.Rect) {
	return func(p *ui.Painter, r ui.Rect) {
		if len(points) < 2 || r.W < 180 || r.H < 90 {
			return
		}
		left, right := r.X+12, r.X+r.W-87
		top, bottom := r.Y+14, r.Y+r.H-21
		low, high := points[0].Equity, points[0].Equity
		for _, point := range points {
			low, high = min(low, point.Equity), max(high, point.Equity)
		}
		padding := max((high-low)*.06, math.Abs(high)*.0001)
		low, high = low-padding, high+padding
		if high == low {
			return
		}
		y := func(v float64) float32 { return bottom - float32((v-low)/(high-low))*(bottom-top) }
		for j := range 4 {
			price := low + (high-low)*float64(j)/3
			line := y(price)
			p.Line(left, line, right, line, 1, border)
			p.Text(right+7, line+3, formatPrice(price), 11, muted)
		}
		step := (right - left) / float32(len(points)-1)
		for j := 1; j < len(points); j++ {
			x := left + float32(j)*step
			p.Line(x-step, y(points[j-1].Equity), x, y(points[j].Equity), 1.5, cyan)
		}
	}
}

type overlayMemo struct {
	first          *engine.Candle
	count, variant int
	full           []priceOverlay
}

type priceOverlay struct {
	points []*float64
	color  ui.Color
}

func (a *desktop) marketChart(c *ui.Context, chart ui.Element, bars []engine.Candle, up, down ui.Color) {
	count, _ := strconv.Atoi(a.zoom)
	count = min(max(1, count), len(bars))
	offset := max(0, min(len(bars)-count, a.chartOffset))
	end := len(bars) - offset
	start := end - count
	visible := bars[start:end]
	x, y, over := chart.PointerPosition()
	dx, _, drag := chart.Dragged()
	if drag {
		a.chartDrag += dx
		steps := int(a.chartDrag / 8)
		if steps != 0 {
			a.chartOffset = max(0, min(len(bars)-count, offset+steps))
			a.chartDrag -= float32(steps * 8)
		}
	} else {
		a.chartDrag = 0
	}
	chart.Focusable().Label(tr(c, "Candlestick chart. Left and right arrows pan, use the chart menu to zoom.")).
		HandleInput(func(ev ui.InputEvent) bool {
			switch {
			case ev.Kind == ui.InputZoom:
				a.zoomChart(ev.Scale > 1)
				return true
			case ev.Kind == ui.InputScroll && ev.Mods&ui.Ctrl != 0:
				a.zoomChart(ev.DY < 0)
				return true
			case ev.Kind == ui.InputKeyDown && (ev.Key == ui.KeyLeft || ev.Key == ui.KeyRight):
				step := max(1, count/8)
				if ev.Key == ui.KeyRight {
					step = -step
				}
				a.chartOffset = max(0, min(len(bars)-count, a.chartOffset+step))
				return true
			}
			return false
		})
	chart.PopoverMenu(func(menu *ui.Menu) {
		if menu.Item("Return to latest bar").Chosen() {
			a.chartOffset = 0
		}
		if menu.Item("Zoom in").Chosen() {
			a.zoomChart(true)
		}
		if menu.Item("Zoom out").Chosen() {
			a.zoomChart(false)
		}
	})
	overlays := a.priceIndicators(bars, start, end)
	chart.Draw(drawCandles(visible, up, down, a.volume, overlays)).
		DrawOver(func(p *ui.Painter, r ui.Rect) {
			if !over || r.W < 200 || x < 14 || x >= r.W-95 || y < 18 || y > r.H-48 {
				return
			}
			width := r.W - 109
			index := min(len(visible)-1, int((x-14)/width*float32(len(visible))))
			bar := visible[index]
			mid := r.X + 14 + (float32(index)+.5)*width/float32(len(visible))
			p.Line(mid, r.Y+18, mid, r.Y+r.H-48, 1, muted)
			p.Line(r.X+14, r.Y+y, r.X+r.W-95, r.Y+y, 1, muted)
			label := fmt.Sprintf("%s UTC   O %s   H %s   L %s   C %s", time.UnixMilli(bar.Timestamp).UTC().Format("01/02 15:04"),
				formatPrice(bar.Open), formatPrice(bar.High), formatPrice(bar.Low), formatPrice(bar.Close))
			p.Fill(ui.Rect{X: r.X + 12, Y: r.Y + r.H - 28, W: r.W - 24, H: 20}, raised, 2)
			p.Text(r.X+20, r.Y+r.H-15, label, 11, ink)
		})
}

var zoomValues = []string{"40", "80", "160", "280", "560", "1000"}

func (a *desktop) zoomChart(zoomIn bool) {
	at := max(0, slices.Index(zoomValues, a.zoom))
	step := 1
	if zoomIn {
		step = -1
	}
	a.zoom = zoomValues[max(0, min(len(zoomValues)-1, at+step))]
}

func (a *desktop) priceIndicators(bars []engine.Candle, start, end int) []priceOverlay {
	variant := 0
	for i, on := range []bool{a.sma20, a.sma50, a.ema20, a.bb} {
		if on {
			variant |= 1 << i
		}
	}
	if variant == 0 {
		return nil
	}
	memo := &a.chartMemo
	crop := func(full []priceOverlay) []priceOverlay {
		out := make([]priceOverlay, len(full))
		for i, v := range full {
			out[i] = priceOverlay{v.points[start:end], v.color}
		}
		return out
	}
	if memo.first == &bars[0] && memo.count == len(bars) && memo.variant == variant {
		return crop(memo.full)
	}
	var layers []priceOverlay
	add := func(expression string, color ui.Color) {
		f := engine.EvaluateFactor(expression, bars)
		if f.OK {
			layers = append(layers, priceOverlay{f.Values, color})
		}
	}
	if a.sma20 {
		add("ts_mean(close, 20)", cyan)
	}
	if a.sma50 {
		add("ts_mean(close, 50)", amber)
	}
	if a.bb {
		add("ts_mean(close, 20) + 2 * ts_std_dev(close, 20)", muted)
		add("ts_mean(close, 20) - 2 * ts_std_dev(close, 20)", muted)
	}
	if a.ema20 {
		points := make([]*float64, len(bars))
		ema := 0.0
		for i, b := range bars {
			if i < 20 {
				ema += b.Close / 20
			} else {
				ema += (b.Close - ema) * 2 / 21
			}
			if i >= 19 {
				value := ema
				points[i] = &value
			}
		}
		layers = append(layers, priceOverlay{points, ui.RGB(196, 146, 248)})
	}
	*memo = overlayMemo{&bars[0], len(bars), variant, layers}
	return crop(layers)
}

func (a *desktop) indicatorControls(c *ui.Context) {
	b := ui.Button(c, tr(c, "Indicators")).Tooltip("Moving averages, Bollinger bands and volume")
	if b.Clicked() {
		a.indicatorsOpen = !a.indicatorsOpen
	}
	ui.Popover(c, b, &a.indicatorsOpen, func() {
		ui.Column(c).Width(195).Padding(10).Gap(7).Children(func() {
			ui.Checkbox(c, &a.sma20, tr(c, "SMA 20"))
			ui.Checkbox(c, &a.sma50, tr(c, "SMA 50"))
			ui.Checkbox(c, &a.ema20, tr(c, "EMA 20"))
			ui.Checkbox(c, &a.bb, tr(c, "Bollinger bands"))
			ui.Checkbox(c, &a.volume, tr(c, "Volume"))
		})
	})
}
