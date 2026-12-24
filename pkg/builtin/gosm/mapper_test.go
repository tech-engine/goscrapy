package gosm

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/worker"
	"github.com/tidwall/gjson"
)

type MockResponse struct {
	core.ISelector
	body []byte
}

func (m *MockResponse) Header() http.Header          { return nil }
func (m *MockResponse) Body() io.ReadCloser          { return nil }
func (m *MockResponse) Bytes() []byte                { return m.body }
func (m *MockResponse) StatusCode() int              { return 200 }
func (m *MockResponse) Cookies() []*http.Cookie      { return nil }
func (m *MockResponse) Request() *http.Request       { return nil }
func (m *MockResponse) Meta(string) (any, bool)      { return nil, false }
func (m *MockResponse) Detach() core.IResponseReader { return m }

func NewMockResponse(htmlContent string) *MockResponse {
	sel, _ := worker.NewSelector(strings.NewReader(htmlContent))
	return &MockResponse{
		ISelector: sel,
		body:      []byte(htmlContent),
	}
}

var testHTML = `
<html>
	<body>
		<h1>The Go Programming Language</h1>
		<span class="price">45.99</span>
		<div class="category">Education</div>
		<p class="author">Alan Donovan</p>
		<a class="buy-link" href="https://example.com/buy">Buy Now</a>
		<p class="star-rating Three"></p>
		<ul class="tags">
			<li class="tag">Programming</li>
			<li class="tag">Go</li>
			<li class="tag">Google</li>
		</ul>
	</body>
</html>
`

func TestMap_CSS_SingleValue(t *testing.T) {
	type Record struct {
		Title    string `gos_css:"h1"`
		Category string `gos_css:".category"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, "The Go Programming Language", r.Title)
	assert.Equal(t, "Education", r.Category)
}

func TestMap_CSS_Slice(t *testing.T) {
	type Record struct {
		Tags []string `gos_css:".tag"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, []string{"Programming", "Go", "Google"}, r.Tags)
}

func TestMap_XPath_SingleValue(t *testing.T) {
	type Record struct {
		Price  float64 `gos_xpath:"//span[@class='price']"`
		Author string  `gos_xpath:"//p[@class='author']"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, 45.99, r.Price)
	assert.Equal(t, "Alan Donovan", r.Author)
}

func TestMap_XPath_Slice(t *testing.T) {
	type Record struct {
		Tags []string `gos_xpath:"//li[@class='tag']"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, []string{"Programming", "Go", "Google"}, r.Tags)
}

func TestMap_CSS_XPath_Mixed(t *testing.T) {
	type Record struct {
		Title  string  `gos_css:"h1"`
		Price  float64 `gos_xpath:"//span[@class='price']"`
		Author string  `gos_xpath:"//p[@class='author']"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, "The Go Programming Language", r.Title)
	assert.Equal(t, 45.99, r.Price)
	assert.Equal(t, "Alan Donovan", r.Author)
}

func TestMap_CSS_Attribute(t *testing.T) {
	type Record struct {
		Link   string `gos_css:".buy-link@href"`
		Rating string `gos_css:".star-rating@class"`
		Title  string `gos_css:"h1"` // no @attr -> Text()
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, "https://example.com/buy", r.Link)
	assert.Equal(t, "star-rating Three", r.Rating)
	assert.Equal(t, "The Go Programming Language", r.Title)
}

func TestMap_XPath_Attribute(t *testing.T) {
	type Record struct {
		Link string `gos_xpath:"//a[@class='buy-link']@href"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, "https://example.com/buy", r.Link)
}

func TestMap_Attribute_Slices(t *testing.T) {
	type Record struct {
		AllTags []string `gos_css:".tag@class"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, []string{"tag", "tag", "tag"}, r.AllTags)
}

func TestMap_Attribute_Missing(t *testing.T) {
	type Record struct {
		MissingAttr string `gos_css:"h1@nonexistent"`
		NoSelector  string `gos_css:"@href"`
	}

	var r Record
	err := Map(NewMockResponse(testHTML), &r)
	assert.NoError(t, err)
	assert.Empty(t, r.MissingAttr)
	assert.Empty(t, r.NoSelector)
}

var atHTML = `
<html>
	<body>
		<a class="mail" href="mailto:me@example.com" title="Mail me">Email</a>
		<a class="web" href="https://example.com" :href="dyn">Web</a>
		<p id="user@home" class="apos">It's here</p>
		<ul class="list">
			<li>One</li>
		</ul>
	</body>
</html>
`

func TestMap_CSS_AtInSelector(t *testing.T) {
	type Record struct {
		Mail      string `gos_css:"a[href*=\"@\"]"`
		MailTitle string `gos_css:"a[href*=\"@\"]@title"`
		NotMail   string `gos_css:"a:not([href*=\"@\"])"`
		Home      string `gos_css:"#user\\@home"`
		Apos      string `gos_css:"p:matches(It's)@class"`
		Dynamic   string `gos_css:"a.web@:href"`
	}

	var r Record
	err := Map(NewMockResponse(atHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, "Email", r.Mail)
	assert.Equal(t, "Mail me", r.MailTitle)
	assert.Equal(t, "Web", r.NotMail)
	assert.Equal(t, "It's here", r.Home)
	assert.Equal(t, "apos", r.Apos)
	assert.Equal(t, "dyn", r.Dynamic)
}

func TestMap_CSS_SelectorList(t *testing.T) {
	type Record struct {
		Links   []string `gos_css:"a.web, a.mail"`
		Hrefs   []string `gos_css:"a.web, a.mail@href"`
		Classes []string `gos_css:"a[href*=\"@\"], p@class"`
		First   string   `gos_css:"p, a"`
	}

	var r Record
	err := Map(NewMockResponse(atHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, []string{"Email", "Web"}, r.Links)
	assert.Equal(t, []string{"mailto:me@example.com", "https://example.com"}, r.Hrefs)
	assert.Equal(t, []string{"mail", "apos"}, r.Classes)
	assert.Equal(t, "Email", r.First)
}

func TestMap_XPath_AttributeStep(t *testing.T) {
	type Record struct {
		Links     []string `gos_xpath:"//a/@href"`
		Web       string   `gos_xpath:"//a[@class='web']/@href"`
		MailTitle string   `gos_xpath:"//a[contains(@href,'@')]@title"`
		Dynamic   string   `gos_xpath:"//a[@class='web']@:href"`
		List      string   `gos_xpath:"//li/..@class"`
	}

	var r Record
	err := Map(NewMockResponse(atHTML), &r)
	assert.NoError(t, err)
	assert.Equal(t, []string{"mailto:me@example.com", "https://example.com"}, r.Links)
	assert.Equal(t, "https://example.com", r.Web)
	assert.Equal(t, "Mail me", r.MailTitle)
	assert.Equal(t, "dyn", r.Dynamic)
	assert.Equal(t, "list", r.List)
}

func TestParseAttrCSS(t *testing.T) {
	tests := []struct {
		tag  string
		sel  string
		attr string
	}{
		{
			tag:  "h1",
			sel:  "h1",
			attr: "",
		},
		{
			tag:  "article.product_pod h3 a@href",
			sel:  "article.product_pod h3 a",
			attr: "href",
		},
		{
			tag:  "a @href",
			sel:  "a ",
			attr: "href",
		},
		{
			tag:  "a@ href ",
			sel:  "a",
			attr: "href",
		},
		{
			tag:  "a@",
			sel:  "a",
			attr: "",
		},
		{
			tag:  "@href",
			sel:  "@href",
			attr: "",
		},
		{
			tag:  `a[href*="@"]`,
			sel:  `a[href*="@"]`,
			attr: "",
		},
		{
			tag:  `a[href*="@"]@title`,
			sel:  `a[href*="@"]`,
			attr: "title",
		},
		{
			tag:  `#user\@home`,
			sel:  `#user\@home`,
			attr: "",
		},
		{
			tag:  "a/*@x*/b",
			sel:  "a/*@x*/b",
			attr: "",
		},
		{
			tag:  "p:matches(It's)@class",
			sel:  "p:matches(It's)",
			attr: "class",
		},
		{
			tag:  "[class#=it's]@class",
			sel:  "[class#=it's]",
			attr: "class",
		},
		{
			tag:  "a.web@:href",
			sel:  "a.web",
			attr: ":href",
		},
		{
			tag:  "img@[src]",
			sel:  "img",
			attr: "[src]",
		},
		{
			tag:  "svg@viewBox",
			sel:  "svg",
			attr: "viewBox",
		},
		{
			tag:  "a.mail, a.web",
			sel:  "a.mail, a.web",
			attr: "",
		},
		{
			tag:  "a.mail, a.web@href",
			sel:  "a.mail, a.web",
			attr: "href",
		},
		{
			tag:  `a[href*="@"], p`,
			sel:  `a[href*="@"], p`,
			attr: "",
		},
		{
			tag:  `a[href*="@"], p@class`,
			sel:  `a[href*="@"], p`,
			attr: "class",
		},
	}

	for _, tt := range tests {
		sel, attr := parseAttrCSS(tt.tag)
		assert.Equal(t, tt.sel, sel, tt.tag)
		assert.Equal(t, tt.attr, attr, tt.tag)
	}
}

func TestParseAttrXPath(t *testing.T) {
	tests := []struct {
		tag  string
		sel  string
		attr string
	}{
		{
			tag:  "//p[@class='instock availability']",
			sel:  "//p[@class='instock availability']",
			attr: "",
		},
		{
			tag:  "//a[@class='title']@href",
			sel:  "//a[@class='title']",
			attr: "href",
		},
		{
			tag:  "//a@href",
			sel:  "//a",
			attr: "href",
		},
		{
			tag:  "(//a)[1]@href",
			sel:  "(//a)[1]",
			attr: "href",
		},
		{
			tag:  "//*@href",
			sel:  "//*",
			attr: "href",
		},
		{
			tag:  "//li/..@class",
			sel:  "//li/..",
			attr: "class",
		},
		{
			tag:  "//café@data-c",
			sel:  "//café",
			attr: "data-c",
		},
		{
			tag:  "//a @ href ",
			sel:  "//a ",
			attr: "href",
		},
		{
			tag:  "//a@",
			sel:  "//a",
			attr: "",
		},
		{
			tag:  "//a[contains(@href,'@')]",
			sel:  "//a[contains(@href,'@')]",
			attr: "",
		},
		{
			tag:  `//a[.="it's"]@title`,
			sel:  `//a[.="it's"]`,
			attr: "title",
		},
		{
			tag:  `//a[.="["]@title`,
			sel:  `//a[.="["]`,
			attr: "title",
		},
		{
			tag:  "//a[contains(.,')')]@title",
			sel:  "//a[contains(.,')')]",
			attr: "title",
		},
		{
			tag:  "//a[@class='web']@:href",
			sel:  "//a[@class='web']",
			attr: ":href",
		},
		{
			tag:  "//a/@href",
			sel:  "//a/@href",
			attr: "",
		},
		{
			tag:  "//a[@class='web']/ @href",
			sel:  "//a[@class='web']/ @href",
			attr: "",
		},
		{
			tag:  "//@href",
			sel:  "//@href",
			attr: "",
		},
		{
			tag:  "@href",
			sel:  "@href",
			attr: "",
		},
		{
			tag:  "//a | @title",
			sel:  "//a | @title",
			attr: "",
		},
		{
			tag:  "count(//a/@href)",
			sel:  "count(//a/@href)",
			attr: "",
		},
		{
			tag:  "//a]@href",
			sel:  "//a]",
			attr: "href",
		},
		{
			tag:  "//a[1@href",
			sel:  "//a[1@href",
			attr: "",
		},
		{
			tag:  "//a'@href",
			sel:  "//a'@href",
			attr: "",
		},
	}

	for _, tt := range tests {
		sel, attr := parseAttrXPath(tt.tag)
		assert.Equal(t, tt.sel, sel, tt.tag)
		assert.Equal(t, tt.attr, attr, tt.tag)
	}
}

// a selector stays whole, and the selector with @attr splits back to it
func TestParseAttr_RoundTrip(t *testing.T) {
	css := []string{
		"h1",
		"article.product_pod h3 a",
		"ul > li:nth-child(2n+1)",
		`a[href*="@"]`,
		"a[title='x@y']",
		`#user\@home`,
		`a:not([href*="@"])`,
		"p:matches(It's)",
		"[class#=it's]",
		"a/*@x*/b",
		"h1, h2",
		`a[href*="@"], p`,
		"a:not(.x, .y)",
	}
	xpath := []string{
		"//h1",
		"//a[@class='buy-link']",
		"//a[contains(@href,'@')]",
		`//a[.="it's"]`,
		`//a[.="["]`,
		"(//a)[1]",
		"//li/..",
		"//*",
		"//café",
		"//a | //p",
		"//a/@href",
	}
	names := []string{
		"href",
		":href",
		"data-id",
		"viewBox",
	}

	for _, s := range css {
		sel, attr := parseAttrCSS(s)
		assert.Equal(t, s, sel, s)
		assert.Empty(t, attr, s)

		for _, name := range names {
			sel, attr := parseAttrCSS(s + "@" + name)
			assert.Equal(t, s, sel, s+"@"+name)
			assert.Equal(t, name, attr, s+"@"+name)
		}
	}

	for _, s := range xpath {
		sel, attr := parseAttrXPath(s)
		assert.Equal(t, s, sel, s)
		assert.Empty(t, attr, s)

		for _, name := range names {
			sel, attr := parseAttrXPath(s + "@" + name)
			assert.Equal(t, s, sel, s+"@"+name)
			assert.Equal(t, name, attr, s+"@"+name)
		}
	}
}

// a split loses nothing, the tag is the selector, or the selector, @ and the attr
func FuzzParseAttr(f *testing.F) {
	seeds := []string{
		"a@href",
		`a[href*="@"]@title`,
		`#user\@home`,
		"//a/@href",
		"//a[contains(@href,'@')]@title",
		"//a]@href",
		"@",
		"a@ ",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	parsers := []func(string) (string, string){
		parseAttrCSS,
		parseAttrXPath,
	}

	f.Fuzz(func(t *testing.T, tag string) {
		for _, parse := range parsers {
			sel, attr := parse(tag)
			if sel == tag {
				assert.Empty(t, attr, tag)
				continue
			}

			rest, ok := strings.CutPrefix(tag, sel+"@")
			assert.True(t, ok, tag)
			assert.Equal(t, strings.TrimSpace(rest), attr, tag)
		}
	})
}

func TestMap_JSON_ScalarTypes(t *testing.T) {
	src := gjson.Parse(`{"name":"Alice","age":30,"score":98.5,"active":true}`)

	type Record struct {
		Name   string  `gos:"name"`
		Age    int     `gos:"age"`
		Score  float64 `gos:"score"`
		Active bool    `gos:"active"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Equal(t, "Alice", r.Name)
	assert.Equal(t, 30, r.Age)
	assert.Equal(t, 98.5, r.Score)
	assert.True(t, r.Active)
}

func TestMap_JSON_MissingKey(t *testing.T) {
	src := gjson.Parse(`{"name":"Alice"}`)

	type Record struct {
		Name    string `gos:"name"`
		Missing string `gos:"nonexistent"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Equal(t, "Alice", r.Name)
	assert.Empty(t, r.Missing)
}

func TestMap_JSON_NestedStruct(t *testing.T) {
	src := gjson.Parse(`{"top":"hello","nested":{"a":"world","b":42}}`)

	type Inner struct {
		A string `gos:"a"`
		B int    `gos:"b"`
	}
	type Record struct {
		Top   string `gos:"top"`
		Inner Inner  `gos:"nested"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Equal(t, "hello", r.Top)
	assert.Equal(t, "world", r.Inner.A)
	assert.Equal(t, 42, r.Inner.B)
}

func TestMap_JSON_NestedPtrStruct(t *testing.T) {
	src := gjson.Parse(`{"data":{"val":"ok"}}`)

	type Inner struct {
		Val string `gos:"val"`
	}
	type Record struct {
		Inner *Inner `gos:"data"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.NotNil(t, r.Inner)
	assert.Equal(t, "ok", r.Inner.Val)
}

func TestMap_JSON_ArraySlice(t *testing.T) {
	src := gjson.Parse(`{"items":[{"name":"A","price":1.5},{"name":"B","price":2.5},{"name":"C","price":3.5}]}`)

	type Record struct {
		Prices []float64 `gos:"items.#.price"`
		Names  []string  `gos:"items.#.name"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Equal(t, []float64{1.5, 2.5, 3.5}, r.Prices)
	assert.Equal(t, []string{"A", "B", "C"}, r.Names)
}

func TestMap_UnexportedFieldsSkipped(t *testing.T) {
	src := gjson.Parse(`{"name":"visible","secret":"hidden"}`)

	type Record struct {
		Public  string `gos:"name"`
		private string `gos:"secret"` //nolint:unused
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Equal(t, "visible", r.Public)
	assert.Empty(t, r.private)
}

func TestMap_RawBytesSource(t *testing.T) {
	type Record struct {
		X int `gos:"x"`
	}

	var r Record
	err := Map([]byte(`{"x":99}`), &r)
	assert.NoError(t, err)
	assert.Equal(t, 99, r.X)
}

func TestMap_RawStringSource(t *testing.T) {
	type Record struct {
		X int `gos:"x"`
	}

	var r Record
	err := Map(`{"x":77}`, &r)
	assert.NoError(t, err)
	assert.Equal(t, 77, r.X)
}

func TestMap_JSON_SliceOfStructs(t *testing.T) {
	src := gjson.Parse(`{"items":[{"name":"A","val":1},{"name":"B","val":2}]}`)

	type Item struct {
		Name string `gos:"name"`
		Val  int    `gos:"val"`
	}
	type Record struct {
		Items []Item `gos:"items"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Len(t, r.Items, 2)
	assert.Equal(t, "A", r.Items[0].Name)
	assert.Equal(t, 1, r.Items[0].Val)
	assert.Equal(t, "B", r.Items[1].Name)
	assert.Equal(t, 2, r.Items[1].Val)
}

func TestMap_JSON_RecursiveArrayMapping(t *testing.T) {
	src := gjson.Parse(`{"203": [["Monday", 1], ["Tuesday", 2]]}`)

	type DayHour struct {
		Day string `gos:"0"`
		Val int    `gos:"1"`
	}
	type Record struct {
		Hours []DayHour `gos:"203"`
	}

	var r Record
	err := Map(src, &r)
	assert.NoError(t, err)
	assert.Len(t, r.Hours, 2)
	assert.Equal(t, "Monday", r.Hours[0].Day)
	assert.Equal(t, 1, r.Hours[0].Val)
	assert.Equal(t, "Tuesday", r.Hours[1].Day)
	assert.Equal(t, 2, r.Hours[1].Val)
}

func TestMap_BoolExistence(t *testing.T) {
	// valid boolean strings
	src1 := gjson.Parse(`{"a":"true", "b":"0", "c":""}`)
	type Record1 struct {
		A bool `gos:"a"`
		B bool `gos:"b"`
		C bool `gos:"c"`
	}
	var r1 Record1
	_ = Map(src1, &r1)
	assert.True(t, r1.A)
	assert.False(t, r1.B)
	assert.False(t, r1.C)

	// existence check (non boolean strings)
	src2 := gjson.Parse(`{"present":"In stock", "missing":""}`)
	type Record2 struct {
		Present bool `gos:"present"`
		Missing bool `gos:"missing"`
	}
	var r2 Record2
	_ = Map(src2, &r2)
	assert.True(t, r2.Present)
	assert.False(t, r2.Missing)
}

func TestMap_NonPointerTarget_ReturnsError(t *testing.T) {
	type Record struct {
		X int `gos:"x"`
	}

	var r Record
	err := Map(`{"x":1}`, r)
	assert.Error(t, err)
}
