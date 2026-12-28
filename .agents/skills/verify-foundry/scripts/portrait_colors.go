// Decodes the JPEG on standard input and prints its size and the colors in the
// middle and at the outer corner of each quarter: top left, top right, bottom
// left, bottom right. control-foundry builds it at launch, because Python's
// standard library has no JPEG decoder.
package main

import (
	"encoding/json"
	"fmt"
	"image/jpeg"
	"os"
)

func main() {
	img, err := jpeg.Decode(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "the JPEG does not decode")
		os.Exit(1)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var quarters [][][3]uint32
	for _, at := range [][4]int{
		{w / 4, h / 4, w / 50, h / 50},
		{w * 3 / 4, h / 4, w - 1 - w/50, h / 50},
		{w / 4, h * 3 / 4, w / 50, h - 1 - h/50},
		{w * 3 / 4, h * 3 / 4, w - 1 - w/50, h - 1 - h/50},
	} {
		var colors [][3]uint32
		for i := 0; i < 4; i += 2 {
			r, g, bl, _ := img.At(b.Min.X+at[i], b.Min.Y+at[i+1]).RGBA()
			colors = append(colors, [3]uint32{r >> 8, g >> 8, bl >> 8})
		}
		quarters = append(quarters, colors)
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"width": w, "height": h, "quarters": quarters}); err != nil {
		os.Exit(1)
	}
}
