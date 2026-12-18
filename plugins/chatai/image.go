package chatai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/gif"
	"image/jpeg"
	"net/http"

	"MacArthurGo/plugins/essentials"
)

var ErrChatImage = errors.New("unable to read chat image")

// Keep temporary URLs out of model requests and error messages.
func fetchChatImage(ctx context.Context, uri string) ([]byte, string, error) {
	image, err := essentials.FetchImageData(ctx, uri)
	if err != nil {
		return nil, "", ErrChatImage
	}
	data, kind, err := processChatImage(image.Bytes())
	if err != nil {
		return nil, "", ErrChatImage
	}
	return data, "image/" + kind, nil
}

func processChatImage(imgBody []byte) ([]byte, string, error) {
	switch imgType := http.DetectContentType(imgBody); imgType {
	case "image/jpeg":
		return imgBody, "jpeg", nil
	case "image/png":
		return imgBody, "png", nil
	case "image/gif":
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
		return nil, "", fmt.Errorf("unsupported image type: %s", imgType)
	}
}
