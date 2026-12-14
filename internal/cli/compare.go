package cli

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/png" // a shot to compare with is one
)

// compare says how a picture differs from an earlier one, pixel by pixel.
func compare(was, now []byte) (string, error) {
	a, _, err := image.Decode(bytes.NewReader(was))
	if err != nil {
		return "", errors.New("the picture to compare with is not a .png")
	}
	b, _, err := image.Decode(bytes.NewReader(now))
	if err != nil {
		return "", err
	}
	if a.Bounds().Size() != b.Bounds().Size() {
		return fmt.Sprintf("another size: it was %dx%d and is %dx%d", a.Bounds().Dx(), a.Bounds().Dy(), b.Bounds().Dx(), b.Bounds().Dy()), nil
	}
	n, box := 0, image.Rectangle{}
	ab, bb := a.Bounds(), b.Bounds()
	for y := range ab.Dy() {
		for x := range ab.Dx() {
			r1, g1, b1, a1 := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			r2, g2, b2, a2 := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				n++
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if n == 0 {
		return "no pixel differs", nil
	}
	return fmt.Sprintf("%d pixels differ (%.2f%%), within %dx%d at %d,%d", n, 100*float64(n)/float64(ab.Dx()*ab.Dy()), box.Dx(), box.Dy(), box.Min.X, box.Min.Y), nil
}
