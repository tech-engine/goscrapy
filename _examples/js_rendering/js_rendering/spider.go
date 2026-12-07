package js_rendering

import (
	"context"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/pkg/builtin/gosm"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// the quotes are added by a script, so each page is rendered in a browser until they show up
var quotesPage = browser.Steps().WaitFor(".quote")

// open is auto-called by goscrapy during engine startup
func (s *Spider) Open(ctx context.Context) {
	req := s.Request(ctx).Url("https://quotes.toscrape.com/js/")
	s.Parse(quotesPage.Render(req), s.parse)
}

// can be called when spider is about to close
func (s *Spider) Close(ctx context.Context) {
}

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
	s.Logger().Infof("GET: %d %s", resp.StatusCode(), resp.Request().URL)

	var list Listing
	_ = gosm.Map(resp, &list)

	for i := range min(len(list.Texts), len(list.Authors)) {
		s.Yield(&Record{Text: list.Texts[i], Author: list.Authors[i]})
	}

	if list.NextPage == "" {
		return
	}

	next, err := resp.Request().URL.Parse(list.NextPage)
	if err != nil {
		s.Logger().Errorf("next page: %v", err)
		return
	}
	s.Parse(quotesPage.Render(s.Request(ctx).Url(next)), s.parse)
}
