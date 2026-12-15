package captcha_solving

import (
	"context"
	"strings"

	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// an image captcha has no widget to find, e.g. an <img> next to a text field. Fetch the image and
// send its bytes as an Image task, the text the solver reads goes in the field. The image is this
// example's own, so its text is known
const (
	imageURL  = "https://raw.githubusercontent.com/tech-engine/goscrapy/main/_examples/captcha_solving/captcha.png"
	imageText = "k7m3x"
)

func (s *Spider) image(ctx context.Context) {
	req := s.Request(ctx).Url(imageURL)
	s.Parse(req, s.solveImage)
}

func (s *Spider) solveImage(ctx context.Context, resp core.IResponseReader) {
	solved, err := solve(ctx, captcha.Image{
		Body: resp.Bytes(),
	})
	if err != nil {
		s.Logger().Errorf("image: %v", err)
		return
	}

	s.Logger().Infof("image: the solver read %q", solved.Solution.Text)
	s.reportedPlain(ctx, solved, strings.EqualFold(solved.Solution.Text, imageText))
}
