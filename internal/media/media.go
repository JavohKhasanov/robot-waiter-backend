// Package media maps stored image paths to public URLs. Images are served
// from the local media dir so the hall keeps working without internet.
package media

import (
	"path"
	"strconv"
	"strings"
)

// URLPrefix is where the HTTP layer mounts the media dir.
const URLPrefix = "/media"

// ThumbWidth is the width of the card-sized variant stored next to each image.
const ThumbWidth = 640

type Image struct {
	URL      string `json:"url"`
	ThumbURL string `json:"thumb_url"`
}

// ImageFor returns URLs for a stored path such as "dishes/plov.jpg". The
// thumbnail lives next to it as "dishes/plov.640.jpg". Empty path: nil.
func ImageFor(p string) *Image {
	if p == "" {
		return nil
	}
	return &Image{
		URL:      URLPrefix + "/" + p,
		ThumbURL: URLPrefix + "/" + ThumbPath(p),
	}
}

// ThumbPath returns the stored path of the thumbnail for p.
func ThumbPath(p string) string {
	ext := path.Ext(p)
	return strings.TrimSuffix(p, ext) + "." + strconv.Itoa(ThumbWidth) + ext
}
