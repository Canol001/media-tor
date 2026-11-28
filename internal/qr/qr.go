// Package qr makes QR codes: byte data, error correction level M, versions 1
// to 10, which holds up to 213 bytes. That covers the links this program shows.
package qr

import "errors"

// ErrTooLong means the text does not fit in the largest code made here.
var ErrTooLong = errors.New("too much text for a QR code")

type version struct {
	total, eccPerBlock, blocks int
	align                      []int
}

var versions = []version{
	{26, 10, 1, nil}, {44, 16, 1, []int{6, 18}}, {70, 26, 1, []int{6, 22}},
	{100, 18, 2, []int{6, 26}}, {134, 24, 2, []int{6, 30}}, {172, 16, 4, []int{6, 34}},
	{196, 18, 4, []int{6, 22, 38}}, {242, 22, 4, []int{6, 24, 42}}, {292, 22, 5, []int{6, 26, 46}},
	{346, 26, 5, []int{6, 28, 50}},
}

type code struct {
	size     int
	dark     [][]bool
	reserved [][]bool // patterns that data and masks must leave alone
}

// Encode returns the code's modules, row by row; true is dark. A reader needs a
// light border of four modules around it.
func Encode(text string) ([][]bool, error) {
	for i, v := range versions {
		number := i + 1
		countBits := 8
		if number >= 10 {
			countBits = 16
		}
		capacity := v.total - v.eccPerBlock*v.blocks
		if 4+countBits+8*len(text) > 8*capacity {
			continue
		}
		return build(number, v, codewords(text, countBits, capacity, v)), nil
	}
	return nil, ErrTooLong
}

// codewords packs the text and adds the error correction, interleaved.
func codewords(text string, countBits, capacity int, v version) []byte {
	data := make([]byte, 0, capacity)
	var bits, n int
	put := func(value, width int) {
		for i := width - 1; i >= 0; i-- {
			bits = bits<<1 | (value>>i)&1
			if n++; n == 8 {
				data, bits, n = append(data, byte(bits)), 0, 0
			}
		}
	}
	put(4, 4) // byte mode
	put(len(text), countBits)
	for _, b := range []byte(text) {
		put(int(b), 8)
	}
	put(0, min(4, 8*capacity-8*len(data)-n)) // terminator
	if n > 0 {
		put(0, 8-n)
	}
	for pad := 0xEC; len(data) < capacity; pad ^= 0xEC ^ 0x11 {
		data = append(data, byte(pad))
	}

	generator := divisor(v.eccPerBlock)
	short := capacity / v.blocks
	shortBlocks := v.blocks - capacity%v.blocks
	var blocks, checks [][]byte
	for i, at := 0, 0; i < v.blocks; i++ {
		length := short
		if i >= shortBlocks {
			length++
		}
		blocks = append(blocks, data[at:at+length])
		checks = append(checks, remainder(data[at:at+length], generator))
		at += length
	}
	out := make([]byte, 0, v.total)
	for i := 0; i <= short; i++ {
		for _, b := range blocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := range v.eccPerBlock {
		for _, c := range checks {
			out = append(out, c[i])
		}
	}
	return out
}

// Arithmetic in the field of 256 elements used by Reed-Solomon codes.
func multiply(x, y byte) byte {
	z := 0
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11D)
		z ^= int((y>>i)&1) * int(x)
	}
	return byte(z)
}

func divisor(degree int) []byte {
	result := make([]byte, degree)
	result[degree-1] = 1
	root := byte(1)
	for range degree {
		for j := range result {
			result[j] = multiply(result[j], root)
			if j+1 < len(result) {
				result[j] ^= result[j+1]
			}
		}
		root = multiply(root, 2)
	}
	return result
}

func remainder(data, generator []byte) []byte {
	result := make([]byte, len(generator))
	for _, b := range data {
		factor := b ^ result[0]
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i, g := range generator {
			result[i] ^= multiply(g, factor)
		}
	}
	return result
}

func grid(size int) [][]bool {
	g := make([][]bool, size)
	for i := range g {
		g[i] = make([]bool, size)
	}
	return g
}

func (c *code) set(x, y int, dark bool) {
	c.dark[y][x], c.reserved[y][x] = dark, true
}

func abs(v int) int { return max(v, -v) }

func build(number int, v version, data []byte) [][]bool {
	size := 17 + 4*number
	c := &code{size, grid(size), grid(size)}
	// Timing lines.
	for i := range size {
		c.set(6, i, i%2 == 0)
		c.set(i, 6, i%2 == 0)
	}
	// The three corner squares, with their light surrounds.
	for _, centre := range [][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y, ring := centre[0]+dx, centre[1]+dy, max(abs(dx), abs(dy))
				if x >= 0 && x < size && y >= 0 && y < size {
					c.set(x, y, ring != 2 && ring != 4)
				}
			}
		}
	}
	last := len(v.align) - 1
	for i, x := range v.align {
		for j, y := range v.align {
			if i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue // the corner squares are there
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					c.set(x+dx, y+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	c.format(0) // reserves the places; the mask is chosen below
	if number >= 7 {
		rem := number
		for range 12 {
			rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
		}
		bits := number<<12 | rem
		for i := range 18 {
			dark := (bits>>i)&1 != 0
			a, b := size-11+i%3, i/3
			c.set(a, b, dark)
			c.set(b, a, dark)
		}
	}
	// Data snakes upwards and downwards in columns two modules wide.
	i := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for step := range size {
			for j := range 2 {
				x, y := right-j, step
				if (right+1)&2 == 0 {
					y = size - 1 - step
				}
				if !c.reserved[y][x] && i < len(data)*8 {
					c.dark[y][x] = data[i/8]>>(7-i%8)&1 != 0
					i++
				}
			}
		}
	}
	best, lowest := 0, 1<<30
	for mask := range 8 {
		c.mask(mask)
		c.format(mask)
		if p := c.penalty(); p < lowest {
			best, lowest = mask, p
		}
		c.mask(mask) // applying it twice removes it
	}
	c.mask(best)
	c.format(best)
	return c.dark
}

// format writes the error correction level and mask, twice.
func (c *code) format(mask int) {
	data := mask // level M is 00 in the two bits above the mask
	rem := data
	for range 10 {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return (bits>>i)&1 != 0 }
	for i := range 6 {
		c.set(8, i, bit(i))
	}
	c.set(8, 7, bit(6))
	c.set(8, 8, bit(7))
	c.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		c.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		c.set(c.size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		c.set(8, c.size-15+i, bit(i))
	}
	c.set(8, c.size-8, true)
}

func (c *code) mask(mask int) {
	for y := range c.size {
		for x := range c.size {
			var flip bool
			switch mask {
			case 0:
				flip = (x+y)%2 == 0
			case 1:
				flip = y%2 == 0
			case 2:
				flip = x%3 == 0
			case 3:
				flip = (x+y)%3 == 0
			case 4:
				flip = (x/3+y/2)%2 == 0
			case 5:
				flip = x*y%2+x*y%3 == 0
			case 6:
				flip = (x*y%2+x*y%3)%2 == 0
			case 7:
				flip = ((x+y)%2+x*y%3)%2 == 0
			}
			if flip && !c.reserved[y][x] {
				c.dark[y][x] = !c.dark[y][x]
			}
		}
	}
}

// penalty scores how hard the code would be to read; lower is better.
func (c *code) penalty() int {
	total, darkCount := 0, 0
	finder := [11]bool{true, false, true, true, true, false, true}
	for _, across := range []bool{true, false} {
		at := func(line, i int) bool {
			if across {
				return c.dark[line][i]
			}
			return c.dark[i][line]
		}
		for line := range c.size {
			run := 0
			for i := range c.size {
				if i > 0 && at(line, i) == at(line, i-1) {
					run++
				} else {
					run = 1
				}
				if run == 5 {
					total += 3
				} else if run > 5 {
					total++
				}
				if i+11 <= c.size {
					before, after := true, true
					for k := range 11 {
						before = before && at(line, i+k) == finder[k]
						after = after && at(line, i+k) == finder[10-k]
					}
					if before || after {
						total += 40
					}
				}
			}
		}
	}
	for y := range c.size {
		for x := range c.size {
			if c.dark[y][x] {
				darkCount++
			}
			if x > 0 && y > 0 && c.dark[y][x] == c.dark[y][x-1] && c.dark[y][x] == c.dark[y-1][x] && c.dark[y][x] == c.dark[y-1][x-1] {
				total += 3
			}
		}
	}
	return total + 10*(abs(darkCount*100/(c.size*c.size)-50)/5)
}
