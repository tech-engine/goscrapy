package captcha

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/tech-engine/goscrapy/pkg/core"
	"golang.org/x/net/html"
)

// Widget is a captcha on a page
type Widget struct {
	Task Task
	// the widget's element as an XPath, empty for a token the page asks for in its js only
	Element string
	// the form fields the page posts the token in, in the element or its form
	Fields []string
	// the global func the page gets the token in, from data-callback
	Callback string
	// the document FindPage found it in, so Answer doesn't give its token to another one
	doc float64
	// the captcha's id in the hooks, for one the page set up in its js
	hook int
}

// the widgets' markup, as their vendors document it
var markup = []struct {
	kind string
	sel  string
}{
	{
		kind: "recaptcha",
		sel:  ".g-recaptcha[data-sitekey]",
	},
	{
		kind: "hcaptcha",
		// a widget on a button renders in a copy of it, the copy isn't another widget
		sel: ".h-captcha[data-sitekey]:not([data-hcaptcha-source-id])",
	},
	{
		kind: "turnstile",
		sel:  ".cf-turnstile[data-sitekey]",
	},
}

// what a page sets a widget up with, from its data-* attributes or its render call
type params struct {
	SiteKey   string `json:"sitekey"`
	Action    string `json:"action"`
	CData     string `json:"cdata"`
	PageData  string `json:"pagedata"`
	Size      string `json:"size"`
	S         string `json:"s"`
	FieldName string `json:"field_name"`
	NoField   bool   `json:"no_field"`
	// set on a button, a click runs it
	Bound bool `json:"bound"`
	// from reCAPTCHA's execute with a site key
	V3         bool `json:"v3"`
	Enterprise bool `json:"enterprise"`
}

// Find finds the captchas in a page from the markup their vendors document, so it works on any
// response, plain HTTP or a render's. FindPage also finds the ones a page sets up in its own js.
func Find(resp core.IResponseReader) []Widget {
	return find(resp, siteOf(resp.Request()), recaptchaScripts(resp.Css("script[src]").Attr("src")))
}

// siteOf is req's Site, its URL, user agent and proxy
func siteOf(req *http.Request) Site {
	if req == nil {
		return Site{}
	}

	site := Site{
		URL:       req.URL.String(),
		UserAgent: req.Header.Get("User-Agent"),
	}
	site.Proxy, _ = core.ExtractCtxValue(req.Context(), "GOSProxy").(string)

	return site
}

func find(resp core.IResponseReader, site Site, rc recaptchaPage) []Widget {
	var found []Widget
	for _, m := range markup {
		for _, n := range resp.Css(m.sel).GetAll() {
			p, callback := paramsOf(n)
			if p.SiteKey == "" {
				continue
			}

			p.Enterprise = m.kind == "recaptcha" && rc.enterprise
			found = append(found, Widget{
				Task:     newTask(m.kind, site, p, rc.domain),
				Element:  xpathOf(n),
				Fields:   fieldsOf(m.kind, p),
				Callback: callback,
			})
		}
	}

	// a v3 page takes the token from execute, in its js
	if rc.v3 != "" {
		p := params{
			SiteKey:    rc.v3,
			V3:         true,
			Enterprise: rc.enterprise,
		}

		found = append(found, Widget{
			Task: newTask("recaptcha", site, p, rc.domain),
		})
	}

	return found
}

// what a page's reCAPTCHA script says
type recaptchaPage struct {
	enterprise bool
	// the host, empty for www.google.com
	domain string
	// the site key a v3 page loads the script with
	v3 string
}

func recaptchaScripts(srcs []string) recaptchaPage {
	var rc recaptchaPage
	for _, src := range srcs {
		u, err := url.Parse(src)
		if err != nil || (u.Host != "www.google.com" && u.Host != "www.recaptcha.net") {
			continue
		}

		switch u.Path {
		case "/recaptcha/api.js":
		case "/recaptcha/enterprise.js":
			rc.enterprise = true
		default:
			continue
		}

		if u.Host != "www.google.com" {
			rc.domain = u.Host
		}

		// render is explicit, onload or a v3 site key
		if k := u.Query().Get("render"); k != "" && k != "explicit" && k != "onload" {
			rc.v3 = k
		}
	}

	return rc
}

// paramsOf reads a widget's data-* attributes, and its data-callback
func paramsOf(n *html.Node) (params, string) {
	data := make(map[string]string)
	for _, a := range n.Attr {
		if name, ok := strings.CutPrefix(a.Key, "data-"); ok {
			data[name] = a.Val
		}
	}

	return params{
		SiteKey:   data["sitekey"],
		Action:    data["action"],
		CData:     data["cdata"],
		Size:      data["size"],
		S:         data["s"],
		FieldName: data["response-field-name"],
		NoField:   data["response-field"] == "false",
		Bound:     n.Data == "button" || n.Data == "input",
	}, data["callback"]
}

func newTask(kind string, site Site, p params, domain string) Task {
	switch kind {
	case "recaptcha":
		// a button bound with an action runs v3
		if p.V3 || (p.Bound && p.Action != "") {
			return RecaptchaV3{
				Site:       site,
				SiteKey:    p.SiteKey,
				Action:     p.Action,
				Enterprise: p.Enterprise,
				APIDomain:  domain,
			}
		}

		return RecaptchaV2{
			Site:       site,
			SiteKey:    p.SiteKey,
			Invisible:  p.Bound || p.Size == "invisible",
			Enterprise: p.Enterprise,
			S:          p.S,
			APIDomain:  domain,
		}

	case "hcaptcha":
		return Hcaptcha{
			Site:      site,
			SiteKey:   p.SiteKey,
			Invisible: p.Bound || p.Size == "invisible",
		}

	case "turnstile":
		return Turnstile{
			Site:     site,
			SiteKey:  p.SiteKey,
			Action:   p.Action,
			CData:    p.CData,
			PageData: p.PageData,
		}
	}

	return nil
}

// fieldsOf are the form fields the widget's vendor documents for the token
func fieldsOf(kind string, p params) []string {
	switch kind {
	case "recaptcha":
		return []string{"g-recaptcha-response"}

	case "hcaptcha":
		return []string{"h-captcha-response", "g-recaptcha-response"}

	case "turnstile":
		if p.NoField {
			return nil
		}

		if p.FieldName != "" {
			return []string{p.FieldName}
		}

		return []string{"cf-turnstile-response"}
	}

	return nil
}

// xpathOf is n's path, e.g. /html[1]/body[1]/form[1]/div[2], the hooks give the same
func xpathOf(n *html.Node) string {
	var path string
	for ; n != nil && n.Type == html.ElementNode; n = n.Parent {
		i := 1
		for s := n.PrevSibling; s != nil; s = s.PrevSibling {
			if s.Type == html.ElementNode && s.Data == n.Data {
				i++
			}
		}

		path = fmt.Sprintf("/%s[%d]%s", n.Data, i, path)
	}

	return path
}
