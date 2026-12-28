package cancellation

import (
	"strings"
	"time"

	"tasksy/models"

	"gorm.io/gorm"
)

// ProfileStrike is one strike as the mobile app shows it on the user's own profile.
type ProfileStrike struct {
	ID            string     `json:"id"`
	ContractID    string     `json:"contract_id"`
	ContractTitle string     `json:"contract_title"`
	Role          string     `json:"role"`
	ReasonCode    string     `json:"reason_code"`
	Reason        string     `json:"reason"`
	ReasonText    string     `json:"reason_text"`
	CreatedAt     time.Time  `json:"created_at"`
	Active        bool       `json:"active"`
	ClearedAt     *time.Time `json:"cleared_at"`
}

// ProfileStrikes is what /api/user/profile returns under "strikes".
type ProfileStrikes struct {
	Used      int             `json:"used"`
	Max       int             `json:"max"`
	Left      int             `json:"left"`
	Suspended bool            `json:"suspended"`
	Items     []ProfileStrike `json:"items"`
}

// UserStrikes returns a user's strike count and history, newest first. Only strikes that are still
// active count towards the limit; cleared ones (after an admin restored the account) stay in the list.
func UserStrikes(db *gorm.DB, userID string, suspended bool) ProfileStrikes {
	out := ProfileStrikes{Max: models.MaxStrikes, Suspended: suspended, Items: []ProfileStrike{}}

	type row struct {
		ID, ContractID, ContractTitle, Role, ReasonCode, ReasonText string
		CreatedAt                                                   time.Time
		ClearedAt                                                   *time.Time
	}
	var rows []row
	err := db.Table("user_strikes s").
		Select("s.id, s.contract_id, c.title AS contract_title, s.role, s.reason_code, s.reason_text, s.created_at, s.cleared_at").
		Joins("LEFT JOIN contracts c ON c.id = s.contract_id").
		Where("s.user_id = ?", userID).
		Order("s.created_at DESC").
		Scan(&rows).Error
	if err != nil {
		out.Left = out.Max
		return out
	}
	for _, r := range rows {
		active := r.ClearedAt == nil
		if active {
			out.Used++
		}
		out.Items = append(out.Items, ProfileStrike{
			ID: r.ID, ContractID: r.ContractID, ContractTitle: strings.TrimSpace(r.ContractTitle), Role: r.Role,
			ReasonCode: r.ReasonCode, Reason: reasonLabel(r.ReasonCode), ReasonText: r.ReasonText,
			CreatedAt: r.CreatedAt, Active: active, ClearedAt: r.ClearedAt,
		})
	}
	out.Left = out.Max - out.Used
	if out.Left < 0 {
		out.Left = 0
	}
	return out
}

func reasonLabel(code string) string {
	code = strings.ReplaceAll(code, "_", " ")
	if code == "" {
		return ""
	}
	return strings.ToUpper(code[:1]) + code[1:]
}
