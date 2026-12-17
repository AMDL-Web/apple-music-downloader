package artwork

import (
	"slices"

	"github.com/egoist/mygo/ui"
)

// The browser has a much smaller decoded cache and no artwork directory.
// Keep a small picture for the first frame back even after a cover has been
// evicted. Only use it as a final image when big enough for that view.
// 192 images at 128² RGBA including mipmaps cost at most 16 MiB.
const (
	previewSide  = 128
	previewCount = 192
)

type previews struct {
	images map[string]*ui.Bitmap
	order  []string
}

// Both caches are small. Move an existing key to the most recent end
// without allocating a list node per image or reordering on every draw.
func touchCover(order []string, key string) {
	i := slices.Index(order, key)
	copy(order[i:], order[i+1:])
	order[len(order)-1] = key
}

func (p *previews) put(template string, thumb *ui.Bitmap) {
	if thumb == nil {
		return
	}
	if p.images == nil {
		p.images = make(map[string]*ui.Bitmap)
	}
	if old := p.images[template]; old != nil {
		w, h := old.Size()
		x, y := thumb.Size()
		if max(w, h) >= max(x, y) {
			thumb = old
		}
		touchCover(p.order, template)
		p.images[template] = thumb
		return
	}
	if len(p.order) >= previewCount {
		delete(p.images, p.order[0])
		p.order = slices.Delete(p.order, 0, 1)
	}
	p.order = append(p.order, template)
	p.images[template] = thumb
}

func (p *previews) get(template string) ui.ImageSource {
	if b := p.images[template]; b != nil {
		touchCover(p.order, template)
		return b
	}
	return nil
}
