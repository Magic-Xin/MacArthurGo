package chatai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	_ "image/png"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

var ErrChatImage = errors.New("unable to read chat image")

const (
	maxChatImages      = 8
	maxChatImageBytes  = 20 << 20
	maxChatImagePixels = 24_000_000
)

var ErrChatImageLimit = errors.New("图片数量或大小超限，请减少图片或压缩后重试。")

type imageBudget struct{ remaining int }

// Count the complete conversation before downloading any temporary URLs.
func newImageBudget(turns []Turn) (*imageBudget, error) {
	count := 0
	for _, turn := range turns {
		for _, seg := range turn.Content {
			if seg.Type == bot.ImageKind {
				count++
				if count > maxChatImages {
					return nil, ErrChatImageLimit
				}
			}
		}
	}
	return &imageBudget{remaining: maxChatImageBytes}, nil
}

func (b *imageBudget) fetch(ctx context.Context, uri string) ([]byte, string, error) {
	raw, err := essentials.FetchImageDataLimit(ctx, uri, b.remaining)
	if errors.Is(err, essentials.ErrImageSize) {
		return nil, "", ErrChatImageLimit
	}
	if err != nil {
		return nil, "", ErrChatImage
	}
	data, kind, err := processChatImage(raw.Bytes())
	if errors.Is(err, ErrChatImageLimit) {
		return nil, "", err
	}
	if err != nil {
		return nil, "", ErrChatImage
	}
	b.remaining -= max(raw.Len(), len(data))
	if b.remaining < 0 {
		return nil, "", ErrChatImageLimit
	}
	return data, "image/" + kind, nil
}

func processChatImage(imgBody []byte) ([]byte, string, error) {
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(imgBody))
	if err != nil {
		return nil, "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxChatImagePixels/cfg.Height {
		return nil, "", ErrChatImageLimit
	}
	switch kind {
	case "jpeg", "png":
		return imgBody, kind, nil
	case "gif":
		imgTemp, err := gif.Decode(bytes.NewReader(imgBody))
		if err != nil {
			return nil, "", err
		}
		buf := new(bytes.Buffer)
		err = jpeg.Encode(buf, imgTemp, nil)
		if err != nil {
			return nil, "", err
		}
		imgBody = buf.Bytes()

		return imgBody, "jpeg", nil
	default:
		return nil, "", fmt.Errorf("unsupported image type: %s", kind)
	}
}
