package js_rendering

import (
	"github.com/tech-engine/goscrapy/pkg/core"
	"reflect"
)

/*
   json and csv struct field tags are required, if you want the Record to be exported
   or processed by builtin pipelines
*/

type Record struct {
	J      *Job   `json:"-" csv:"-"` // JobId is required
	Text   string `json:"text" csv:"text"`
	Author string `json:"author" csv:"author"`
}

// a quote has one text and one author, so they pair up by index
type Listing struct {
	Texts    []string `gos_css:".quote .text"`
	Authors  []string `gos_css:".quote .author"`
	NextPage string   `gos_css:"li.next a@href"`
}

// modify below code only if you know what you are doing
func (r *Record) Record() *Record {
	return r
}

func (r *Record) RecordKeys() []string {
	dataType := reflect.TypeOf(*r)
	if dataType.Kind() != reflect.Struct {
		panic("Record is not a struct")
	}

	numFields := dataType.NumField()
	keys := make([]string, numFields)

	for i := 0; i < numFields; i++ {
		field := dataType.Field(i)
		csvTag := field.Tag.Get("csv")
		keys[i] = csvTag
	}

	return keys
}

func (r *Record) RecordFlat() []any {

	inputType := reflect.TypeOf(*r)

	if inputType.Kind() != reflect.Struct {
		panic("Record is not a struct")
	}

	inputValue := reflect.ValueOf(*r)

	slice := make([]any, inputType.NumField())

	for i := 0; i < inputType.NumField(); i++ {
		slice[i] = inputValue.Field(i).Interface()
	}
	return slice
}

func (r *Record) Job() core.IJob {
	return r.J
}
