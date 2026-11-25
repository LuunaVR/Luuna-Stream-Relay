package fallbackgen

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
)

// Limits for uploaded images. They are checked from the file header, before any
// pixel data is decoded.
const (
	MaxImageBytes  = 20 << 20
	MaxImagePixels = 40_000_000
	MaxImageDim    = 8192
)

var (
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	jpegMagic = []byte{0xff, 0xd8, 0xff}
)

// decodeImage decodes a PNG or JPEG with Go's memory-safe decoders after
// checking the magic bytes and the declared size.
func decodeImage(data []byte) (image.Image, error) {
	if len(data) == 0 || len(data) > MaxImageBytes {
		return nil, fmt.Errorf("%w: the file is empty or larger than %d MiB", ErrImage, MaxImageBytes>>20)
	}
	isPNG := bytes.HasPrefix(data, pngMagic)
	isJPEG := bytes.HasPrefix(data, jpegMagic)
	if !isPNG && !isJPEG {
		return nil, fmt.Errorf("%w: only PNG and JPEG images are accepted", ErrImage)
	}
	var cfg image.Config
	var err error
	if isPNG {
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	} else {
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("%w: unreadable image header", ErrImage)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxImageDim || cfg.Height > MaxImageDim || cfg.Width*cfg.Height > MaxImagePixels {
		return nil, fmt.Errorf("%w: the image is too large (limit %d x %d and %d megapixels)", ErrImage, MaxImageDim, MaxImageDim, MaxImagePixels/1_000_000)
	}
	var img image.Image
	if isPNG {
		img, err = png.Decode(bytes.NewReader(data))
	} else {
		img, err = jpeg.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("%w: the image could not be decoded", ErrImage)
	}
	return img, nil
}

// rgbImage is a packed 8-bit RGB raster.
type rgbImage struct {
	w, h int
	pix  []uint8 // 3 bytes per pixel
}

func newRGB(w, h int) *rgbImage { return &rgbImage{w: w, h: h, pix: make([]uint8, w*h*3)} }

// toRGB converts any decoded image to RGB, compositing transparency over black.
func toRGB(img image.Image) *rgbImage {
	b := img.Bounds()
	out := newRGB(b.Dx(), b.Dy())
	switch m := img.(type) {
	case *image.YCbCr:
		for y := 0; y < out.h; y++ {
			for x := 0; x < out.w; x++ {
				yi := m.YOffset(b.Min.X+x, b.Min.Y+y)
				ci := m.COffset(b.Min.X+x, b.Min.Y+y)
				r, g, bl := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
				o := (y*out.w + x) * 3
				out.pix[o], out.pix[o+1], out.pix[o+2] = r, g, bl
			}
		}
	case *image.NRGBA:
		for y := 0; y < out.h; y++ {
			for x := 0; x < out.w; x++ {
				i := m.PixOffset(b.Min.X+x, b.Min.Y+y)
				a := uint32(m.Pix[i+3])
				o := (y*out.w + x) * 3
				out.pix[o] = uint8((uint32(m.Pix[i])*a + 127) / 255)
				out.pix[o+1] = uint8((uint32(m.Pix[i+1])*a + 127) / 255)
				out.pix[o+2] = uint8((uint32(m.Pix[i+2])*a + 127) / 255)
			}
		}
	default:
		for y := 0; y < out.h; y++ {
			for x := 0; x < out.w; x++ {
				// RGBA() is alpha-premultiplied: compositing over black is a drop of alpha.
				r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				o := (y*out.w + x) * 3
				out.pix[o], out.pix[o+1], out.pix[o+2] = uint8(r>>8), uint8(g>>8), uint8(bl>>8)
			}
		}
	}
	return out
}

// kernel is a set of per-output-pixel source weights.
type kernel struct {
	start   []int
	weights [][]float32
}

func cubic(x float64) float64 { // Catmull-Rom
	x = math.Abs(x)
	switch {
	case x < 1:
		return 1.5*x*x*x - 2.5*x*x + 1
	case x < 2:
		return -0.5*x*x*x + 2.5*x*x - 4*x + 2
	}
	return 0
}

// makeKernel builds a bicubic kernel for resampling n source samples to m,
// widened when shrinking so that the result is anti-aliased.
func makeKernel(n, m int) kernel {
	scale := float64(n) / float64(m)
	support := 2.0
	filterScale := 1.0
	if scale > 1 {
		support = 2 * scale
		filterScale = scale
	}
	k := kernel{start: make([]int, m), weights: make([][]float32, m)}
	for i := 0; i < m; i++ {
		center := (float64(i)+0.5)*scale - 0.5
		lo := int(math.Ceil(center - support))
		hi := int(math.Floor(center + support))
		var sum float64
		ws := make([]float64, 0, hi-lo+1)
		for j := lo; j <= hi; j++ {
			w := cubic((float64(j) - center) / filterScale)
			ws = append(ws, w)
			sum += w
		}
		if sum == 0 {
			sum = 1
		}
		fw := make([]float32, len(ws))
		for t, w := range ws {
			fw[t] = float32(w / sum)
		}
		k.start[i] = lo
		k.weights[i] = fw
	}
	return k
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// resize scales src to dw x dh with a separable bicubic filter.
func resize(src *rgbImage, dw, dh int) *rgbImage {
	if src.w == dw && src.h == dh {
		return src
	}
	kx := makeKernel(src.w, dw)
	ky := makeKernel(src.h, dh)
	// Horizontal pass: dw x src.h.
	mid := newRGB(dw, src.h)
	for y := 0; y < src.h; y++ {
		row := src.pix[y*src.w*3 : (y+1)*src.w*3]
		for x := 0; x < dw; x++ {
			var r, g, b float32
			for t, w := range kx.weights[x] {
				sx := clampInt(kx.start[x]+t, 0, src.w-1) * 3
				r += w * float32(row[sx])
				g += w * float32(row[sx+1])
				b += w * float32(row[sx+2])
			}
			o := (y*dw + x) * 3
			mid.pix[o], mid.pix[o+1], mid.pix[o+2] = clamp8(r), clamp8(g), clamp8(b)
		}
	}
	out := newRGB(dw, dh)
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var r, g, b float32
			for t, w := range ky.weights[y] {
				sy := clampInt(ky.start[y]+t, 0, src.h-1)
				o := (sy*dw + x) * 3
				r += w * float32(mid.pix[o])
				g += w * float32(mid.pix[o+1])
				b += w * float32(mid.pix[o+2])
			}
			o := (y*dw + x) * 3
			out.pix[o], out.pix[o+1], out.pix[o+2] = clamp8(r), clamp8(g), clamp8(b)
		}
	}
	return out
}

func clamp8(v float32) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// canvas is the coded picture: its visible window (inside the conformance
// window) holds the image letterboxed on black; the rest stays black.
type canvasSpec struct {
	W, H                   int // coded size
	VisX, VisY, VisW, VisH int // visible window
}

// renderContain draws src scaled to fit (never cropped, never stretched) in the
// visible window on a background of bg.
func renderContain(src *rgbImage, cs canvasSpec, bg [3]uint8) *rgbImage {
	c := newRGB(cs.W, cs.H)
	for i := 0; i < len(c.pix); i += 3 {
		c.pix[i], c.pix[i+1], c.pix[i+2] = bg[0], bg[1], bg[2]
	}
	if src == nil {
		return c
	}
	s := math.Min(float64(cs.VisW)/float64(src.w), float64(cs.VisH)/float64(src.h))
	dw := clampInt(int(math.Round(float64(src.w)*s)), 1, cs.VisW)
	dh := clampInt(int(math.Round(float64(src.h)*s)), 1, cs.VisH)
	scaled := resize(src, dw, dh)
	ox := cs.VisX + (cs.VisW-dw)/2
	oy := cs.VisY + (cs.VisH-dh)/2
	for y := 0; y < dh; y++ {
		copy(c.pix[((oy+y)*cs.W+ox)*3:((oy+y)*cs.W+ox+dw)*3], scaled.pix[y*dw*3:(y+1)*dw*3])
	}
	return c
}

// rgbToYUV420 converts to planar 8-bit 4:2:0 using BT.709 coefficients in
// limited ("TV") range, which is what the reference SPS signals. Chroma is the
// average of each 2x2 block.
func rgbToYUV420(c *rgbImage) []byte {
	w, h := c.w, c.h
	out := make([]byte, w*h*3/2)
	yp := out[:w*h]
	up := out[w*h : w*h+w*h/4]
	vp := out[w*h+w*h/4:]
	luma := func(r, g, b float64) float64 { return 0.2126*r + 0.7152*g + 0.0722*b }
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := (y*w + x) * 3
			yp[y*w+x] = uint8(math.Round(16 + 219*luma(float64(c.pix[o]), float64(c.pix[o+1]), float64(c.pix[o+2]))/255))
		}
	}
	for y := 0; y < h/2; y++ {
		for x := 0; x < w/2; x++ {
			var r, g, b float64
			for dy := 0; dy < 2; dy++ {
				for dx := 0; dx < 2; dx++ {
					o := ((2*y+dy)*w + 2*x + dx) * 3
					r += float64(c.pix[o])
					g += float64(c.pix[o+1])
					b += float64(c.pix[o+2])
				}
			}
			r, g, b = r/4, g/4, b/4
			yy := luma(r, g, b)
			cb := 128 + 224*(b-yy)/(255*1.8556)
			cr := 128 + 224*(r-yy)/(255*1.5748)
			up[y*(w/2)+x] = uint8(math.Round(math.Min(240, math.Max(16, cb))))
			vp[y*(w/2)+x] = uint8(math.Round(math.Min(240, math.Max(16, cr))))
		}
	}
	return out
}

// CheckImage validates an upload cheaply, without decoding the pixels: size,
// magic bytes and the declared dimensions. It is what an HTTP handler can call
// before queueing a (slower) generation.
func CheckImage(data []byte) error {
	if len(data) == 0 || len(data) > MaxImageBytes {
		return fmt.Errorf("%w: the file is empty or larger than %d MiB", ErrImage, MaxImageBytes>>20)
	}
	isPNG := bytes.HasPrefix(data, pngMagic)
	isJPEG := bytes.HasPrefix(data, jpegMagic)
	if !isPNG && !isJPEG {
		return fmt.Errorf("%w: only PNG and JPEG images are accepted", ErrImage)
	}
	var cfg image.Config
	var err error
	if isPNG {
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	} else {
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	}
	if err != nil {
		return fmt.Errorf("%w: unreadable image header", ErrImage)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxImageDim || cfg.Height > MaxImageDim || cfg.Width*cfg.Height > MaxImagePixels {
		return fmt.Errorf("%w: the image is too large (limit %d x %d and %d megapixels)", ErrImage, MaxImageDim, MaxImageDim, MaxImagePixels/1_000_000)
	}
	return nil
}
