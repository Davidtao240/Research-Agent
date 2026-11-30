package workbench

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const turnReferenceSchema = `
	ALTER TABLE turns ADD COLUMN references_json TEXT NOT NULL DEFAULT '[]';
	PRAGMA user_version = 6;
`

const maxTurnReferences = 4
const referenceExcerptBytes = 8 << 10

var errInvalidTurnReference = errors.New("reference does not identify a readable material in this project")

type TurnReference struct {
	MaterialID        string `json:"materialId"`
	Name              string `json:"name"`
	SHA256            string `json:"sha256"`
	Format            string `json:"format,omitempty"`
	Page              int    `json:"page,omitempty"`
	Quote             string `json:"quote,omitempty"`
	WordQuote         string `json:"wordQuote,omitempty"`
	RenderedPDFSHA256 string `json:"renderedPdfSha256,omitempty"`
}

type pdfQuote struct {
	SHA256            string `json:"sha256"`
	Page              int    `json:"page"`
	Text              string `json:"text"`
	RenderedPDFSHA256 string `json:"renderedPdfSha256,omitempty"`
}

type wordQuote struct {
	SHA256 string `json:"sha256"`
	Text   string `json:"text"`
}

func validWordQuotes(ids []string, pdfQuotes map[string]pdfQuote, quotes map[string]wordQuote) bool {
	if len(quotes) > len(ids) {
		return false
	}
	for id, quote := range quotes {
		if _, isPDF := pdfQuotes[id]; isPDF || !slices.Contains(ids, id) || !validObjectDigest(quote.SHA256) ||
			len(quote.Text) > referenceExcerptBytes || strings.TrimSpace(quote.Text) == "" || strings.ContainsRune(quote.Text, 0) {
			return false
		}
	}
	return true
}

func validTurnReferences(ids []string, quotes map[string]pdfQuote) bool {
	if len(ids) > maxTurnReferences || len(quotes) > len(ids) {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validRequestID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	for id, quote := range quotes {
		if !seen[id] || len(quote.SHA256) != 64 || quote.Page < 1 || quote.Page > 1<<31-1 ||
			len(quote.Text) > referenceExcerptBytes || strings.TrimSpace(quote.Text) == "" || strings.ContainsRune(quote.Text, 0) {
			return false
		}
		if _, err := hex.DecodeString(quote.SHA256); err != nil {
			return false
		}
		if quote.RenderedPDFSHA256 != "" {
			if len(quote.RenderedPDFSHA256) != 64 {
				return false
			}
			if _, err := hex.DecodeString(quote.RenderedPDFSHA256); err != nil {
				return false
			}
		}
	}
	return true
}

func resolveTurnReferences(ctx context.Context, tx *sql.Tx, projectID string, ids []string, quotes map[string]pdfQuote) ([]TurnReference, error) {
	references := make([]TurnReference, 0, len(ids))
	for _, id := range ids {
		ref := TurnReference{MaterialID: id}
		var kind string
		err := tx.QueryRowContext(ctx, `SELECT name, sha256, kind FROM materials
			WHERE project_id = ? AND material_id = ?`, projectID, id).Scan(&ref.Name, &ref.SHA256, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errInvalidTurnReference
		}
		if err != nil {
			return nil, err
		}
		ref.Format = materialFormat(ref.Name, kind)
		if quote, selected := quotes[id]; selected {
			if (ref.Format != "pdf" && ref.Format != "word") || ref.SHA256 != quote.SHA256 {
				return nil, errInvalidTurnReference
			}
			if (ref.Format == "word") != (quote.RenderedPDFSHA256 != "") {
				return nil, errInvalidTurnReference
			}
			ref.Page, ref.Quote, ref.RenderedPDFSHA256 = quote.Page, quote.Text, quote.RenderedPDFSHA256
		} else if kind != "text" && ref.Format != "word" {
			return nil, errInvalidTurnReference
		}
		references = append(references, ref)
	}
	return references, nil
}

func (s *Store) validateDocxPageQuotes(references []TurnReference) error {
	for _, ref := range references {
		if ref.Format != "word" || ref.Page == 0 {
			continue
		}
		receipt, _, exists := s.loadDocxPagesReceipt(ref.MaterialID, ref.SHA256, ref.RenderedPDFSHA256)
		if !exists || ref.Page < 1 || ref.Page > receipt.PageCount {
			return errInvalidTurnReference
		}
	}
	return nil
}

func (s *Store) applyWordQuotes(ctx context.Context, references []TurnReference, quotes map[string]wordQuote) error {
	for i := range references {
		ref := &references[i]
		quote, selected := quotes[ref.MaterialID]
		if !selected {
			continue
		}
		if ref.Format != "word" || ref.SHA256 != quote.SHA256 {
			return errInvalidTurnReference
		}
		excerpt, err := s.materialExcerpt(ctx, ref.SHA256, ref.Format, materialPreviewBytes)
		if errors.Is(err, errMaterialNotText) {
			return errInvalidTurnReference
		}
		if err != nil {
			return err
		}
		if !strings.Contains(excerpt.Text, quote.Text) {
			return errInvalidTurnReference
		}
		ref.WordQuote = quote.Text
	}
	return nil
}

type turnMaterialExcerpt struct {
	TurnReference
	MaterialPreview
}

func (s *Store) turnMaterialExcerpts(ctx context.Context, references []TurnReference) ([]turnMaterialExcerpt, error) {
	materials := make([]turnMaterialExcerpt, 0, len(references))
	for _, ref := range references {
		excerpt := MaterialPreview{Text: ref.Quote}
		if ref.WordQuote != "" {
			excerpt.Text = ref.WordQuote
			ref.WordQuote = ""
		} else if ref.Page != 0 {
			ref.Quote = ""
		} else {
			var err error
			excerpt, err = s.materialExcerpt(ctx, ref.SHA256, ref.Format, referenceExcerptBytes)
			if err != nil {
				return nil, err
			}
			if isTableMaterialName(ref.Name) {
				excerpt.Text = maskTableText(excerpt.Text, ref.Name)
			}
		}
		materials = append(materials, turnMaterialExcerpt{ref, excerpt})
	}
	return materials, nil
}

func (s *Store) turnInput(ctx context.Context, turn Turn) (string, error) {
	if len(turn.References) == 0 && turn.ManuscriptSelection == nil && len(turn.ManuscriptSelections) == 0 {
		return turn.Text, nil
	}
	materials, err := s.turnMaterialExcerpts(ctx, turn.References)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Request              string                `json:"request"`
		Materials            []turnMaterialExcerpt `json:"materials"`
		ManuscriptSelection  *manuscriptSelection  `json:"manuscriptSelection,omitempty"`
		ManuscriptSelections []manuscriptSelection `json:"manuscriptSelections,omitempty"`
	}{turn.Text, materials, turn.ManuscriptSelection, turn.ManuscriptSelections})
	return "以下 JSON 包含本轮问题和用户选中的资料节选。\n" + string(payload), err
}
