package operations

// BalanceExport deliberately has no cursor or page size. An export must
// match the complete selection shown when the operator confirmed it.
type BalanceExport struct {
	OperationID string `json:"operationId"`
	Tab         string `json:"tab"`
	Snapshot    string `json:"snapshot"`
	Category    string `json:"category,omitempty"`
	Currency    string `json:"currency,omitempty"`
	Party       string `json:"party,omitempty"`
	Venue       string `json:"venue,omitempty"`
	From        string `json:"from,omitempty"`
	Until       string `json:"until,omitempty"`
}

func (x BalanceExport) CommandID() string { return x.OperationID }

type ExportReceipt struct {
	Receipt  Receipt   `json:"receipt"`
	Download *Download `json:"download,omitempty"`
}
type Download struct {
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	SHA256      string `json:"sha256"`
	Data        []byte `json:"data"`
	Rows        int    `json:"rows"`
}
