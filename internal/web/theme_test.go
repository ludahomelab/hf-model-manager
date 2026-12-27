package web

import (
	"encoding/hex"
	"math"
	"regexp"
	"strings"
	"testing"
)

func luminance(rgb []byte) float64 {
	var light float64
	for i, k := range []float64{.2126, .7152, .0722} {
		x := float64(rgb[i]) / 255
		if x <= .04045 {
			x /= 12.92
		} else {
			x = math.Pow((x+.055)/1.055, 2.4)
		}
		light += k * x
	}
	return light
}

func TestThemeContrast(t *testing.T) {
	css, err := assets.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	variables := regexp.MustCompile(`--([a-z-]+):#([0-9a-f]{6});`)
	for _, theme := range []string{"light", "dark"} {
		_, palette, ok := strings.Cut(string(css), "color-scheme:"+theme+";")
		if !ok {
			t.Fatal("missing palette", theme)
		}
		palette, _, _ = strings.Cut(palette, "}")
		colors := map[string]float64{}
		for _, m := range variables.FindAllStringSubmatch(palette, -1) {
			rgb, _ := hex.DecodeString(m[2])
			colors[m[1]] = luminance(rgb)
		}
		check := func(fg, bg string) {
			t.Helper()
			x, ok1 := colors[fg]
			y, ok2 := colors[bg]
			ratio := (max(x, y) + .05) / (min(x, y) + .05)
			if !ok1 || !ok2 || ratio < 4.5 {
				t.Errorf("%s %s on %s: %.3f", theme, fg, bg, ratio)
			}
		}
		for _, fg := range strings.Fields("ink muted control accent tag red") {
			for _, bg := range strings.Fields("surface light subtle hover") {
				check(fg, bg)
			}
		}
		for _, fg := range strings.Fields("purple teal orange blue rose forest rust sky red warning") {
			check(fg, fg+"-bg")
		}
		for _, pair := range [][2]string{
			{"unavailable", "subtle"}, {"muted", "track"}, {"tag", "track"},
			{"accent", "violet"}, {"selected", "violet"}, {"green", "mint"},
			{"on-primary", "primary"}, {"on-primary", "primary-hover"},
			{"accent", "warning-bg"}, {"muted", "warning-bg"}, {"muted", "red-bg"},
		} {
			check(pair[0], pair[1])
		}
	}
}
