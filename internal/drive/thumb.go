package drive

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // formats that can be shrunk
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
)

// ErrNoPreview means no small picture can be made of a file.
var ErrNoPreview = errors.New("no preview is available for this file")

const (
	thumbSide = 400        // longest side of a thumbnail, in pixels
	maxPixels = 40_000_000 // larger pictures would need too much memory
)

// Thumbnail opens a small JPEG copy of a picture, making it first if needed.
// The caller must close it.
func (d *Drive) Thumbnail(user, p string) (*os.File, error) {
	source, info, err := d.Open(user, p)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	// A changed or replaced file gets a new thumbnail.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", p, info.Size(), info.ModTime().UnixNano()))
	name := "thumbs/" + hex.EncodeToString(sum[:16]) + ".jpg"
	if f, err := root.Open(name); !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}

	d.thumbSlots <- struct{}{}
	defer func() { <-d.thumbSlots }()
	small, err := shrink(source)
	if err != nil {
		return nil, err
	}
	tmp := "tmp/" + newID()
	if err := root.WriteFile(tmp, small, 0o600); err != nil {
		return nil, err
	}
	if err := root.Rename(tmp, name); err != nil {
		// Another request may have made it meanwhile.
		_ = root.Remove(tmp)
	}
	return root.Open(name)
}

// shrink decodes a picture and encodes a small, upright JPEG of it.
func shrink(source io.ReadSeeker) ([]byte, error) {
	config, format, err := image.DecodeConfig(source)
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > maxPixels/config.Height {
		return nil, ErrNoPreview
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	turn := 1
	if format == "jpeg" {
		head := make([]byte, 128<<10)
		n, _ := io.ReadFull(source, head)
		turn = orientation(head[:n])
		if _, err := source.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	full, _, err := image.Decode(source)
	if err != nil {
		return nil, ErrNoPreview
	}
	var out bytes.Buffer
	err = jpeg.Encode(&out, scale(full, thumbSide, turn), &jpeg.Options{Quality: 78})
	return out.Bytes(), err
}

// scale reduces src so its longest side is at most side, and turns it
// according to an EXIF orientation. Each new pixel averages up to 16 samples of
// the area it covers, which looks smooth and stays fast on large photos.
func scale(src image.Image, side, turn int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if longest := max(w, h); longest > side {
		w, h = max(1, w*side/longest), max(1, h*side/longest)
	}
	// Orientations 5 to 8 swap width and height.
	outW, outH := w, h
	if turn >= 5 {
		outW, outH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, outW, outH))
	for y := range h {
		y0, y1 := b.Min.Y+y*b.Dy()/h, b.Min.Y+(y+1)*b.Dy()/h
		for x := range w {
			x0, x1 := b.Min.X+x*b.Dx()/w, b.Min.X+(x+1)*b.Dx()/w
			var r, g, bl, n uint32
			for sy := y0; sy < max(y1, y0+1); sy += max(1, (y1-y0)/4) {
				for sx := x0; sx < max(x1, x0+1); sx += max(1, (x1-x0)/4) {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					// Transparent areas become white.
					white := 0xffff - ca
					r, g, bl, n = r+(cr+white)>>8, g+(cg+white)>>8, bl+(cb+white)>>8, n+1
				}
			}
			tx, ty := x, y
			switch turn {
			case 2:
				tx = w - 1 - x
			case 3:
				tx, ty = w-1-x, h-1-y
			case 4:
				ty = h - 1 - y
			case 5:
				tx, ty = y, x
			case 6:
				tx, ty = h-1-y, x
			case 7:
				tx, ty = h-1-y, w-1-x
			case 8:
				tx, ty = y, w-1-x
			}
			dst.SetRGBA(tx, ty, color.RGBA{uint8(r / n), uint8(g / n), uint8(bl / n), 0xff})
		}
	}
	return dst
}

// orientation reads how a camera held a JPEG, from its EXIF data. It returns 1
// (upright) if there is none.
func orientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		marker, size := data[i+1], int(binary.BigEndian.Uint16(data[i+2:]))
		if marker == 0xda || size < 2 || i+2+size > len(data) {
			break // picture data starts, or the file is cut short
		}
		segment := data[i+4 : i+2+size]
		i += 2 + size
		if marker != 0xe1 || len(segment) < 14 || string(segment[:6]) != "Exif\x00\x00" {
			continue
		}
		tiff := segment[6:]
		var order binary.ByteOrder = binary.BigEndian
		if string(tiff[:2]) == "II" {
			order = binary.LittleEndian
		}
		dir := int(order.Uint32(tiff[4:]))
		if dir < 8 || dir > len(tiff)-2 {
			break
		}
		count := int(order.Uint16(tiff[dir:]))
		for e := dir + 2; count > 0 && e+12 <= len(tiff); e, count = e+12, count-1 {
			if order.Uint16(tiff[e:]) == 0x0112 {
				if v := int(order.Uint16(tiff[e+8:])); v >= 1 && v <= 8 {
					return v
				}
			}
		}
		break
	}
	return 1
}
