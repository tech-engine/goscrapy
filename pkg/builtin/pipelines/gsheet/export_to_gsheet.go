package gsheet

import (
	"context"
	"fmt"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

type export2GSheet[OUT any] struct {
	opts          []option.ClientOption
	service       *sheets.Service
	sheetName     string
	spreadSheetId string
	sheetId       int64
}

func New[OUT any](keyFilePath, spreadSheetId string, sheetId int64) *export2GSheet[OUT] {
	return &export2GSheet[OUT]{
		opts:          []option.ClientOption{option.WithAuthCredentialsFile(option.ServiceAccount, keyFilePath)},
		spreadSheetId: spreadSheetId,
		sheetId:       sheetId,
	}
}

func (p *export2GSheet[OUT]) Open(ctx context.Context) error {
	// the service is used after Open returns
	service, err := sheets.NewService(context.WithoutCancel(ctx), p.opts...)

	if err != nil {
		return fmt.Errorf("Export2GSHEET: error creating a service using provided creds %w", err)
	}

	response, err := service.Spreadsheets.Get(p.spreadSheetId).Fields("sheets(properties(sheetId,title))").Context(ctx).Do()

	if err != nil {
		return fmt.Errorf("Export2GSHEET: error getting spreadsheet by id %s %w", p.spreadSheetId, err)
	}

	for _, sheet := range response.Sheets {
		if sheet.Properties.SheetId == p.sheetId {
			p.service = service
			p.sheetName = sheet.Properties.Title
			return nil
		}
	}

	return fmt.Errorf("Export2GSHEET: sheet id %d not found in spreadsheet %s", p.sheetId, p.spreadSheetId)
}

func (p *export2GSheet[OUT]) Close() {
}

func (p *export2GSheet[OUT]) ProcessItem(item engine.IPipelineItem, original core.IOutput[OUT]) error {

	keys := original.RecordKeys()
	var records []any

	for i, v := range original.RecordFlat() {
		// csv:"-" fields aren't exported, e.g. the job
		if keys[i] != "-" {
			records = append(records, v)
		}
	}

	row := &sheets.ValueRange{
		Values: [][]any{records},
	}

	response, err := p.service.Spreadsheets.Values.Append(p.spreadSheetId, p.sheetName, row).
		ValueInputOption("USER_ENTERED").
		InsertDataOption("INSERT_ROWS").
		Context(context.Background()).
		Do()

	if err != nil || response.HTTPStatusCode != 200 {
		return err
	}

	return nil
}
