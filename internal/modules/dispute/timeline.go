package dispute

import (
	"fmt"
	"strings"
	"time"

	"tasksy/models"
)

// TimelineStep is one stage of a contract's life, shown to admins on the dispute page.
type TimelineStep struct {
	Key   string     `json:"key"`
	Label string     `json:"label"`
	Done  bool       `json:"done"`
	At    *time.Time `json:"at"`   // empty when the stage is not reached, or happened before times were recorded
	Note  string     `json:"note"` // who did it, in a few words
}

// ContractTimeline lists the six stages of a contract with when each happened, followed by the two
// stages of the dispute being viewed: when it was raised and how it ended.
func (s *Service) ContractTimeline(contractID, disputeID string) ([]TimelineStep, error) {
	var c models.Contract
	if err := s.db.Preload("Client").Preload("Freelancer").First(&c, "id = ?", contractID).Error; err != nil {
		return nil, err
	}
	var job models.JobPost
	s.db.Select("id", "created_at").First(&job, "id = ?", c.JobPostID)
	var proposal models.Proposal
	s.db.Select("id", "created_at", "updated_at", "bid_amount").First(&proposal, "id = ?", c.ProposalID)

	client := strings.TrimSpace(c.Client.FirstName + " " + c.Client.LastName)
	freelancer := strings.TrimSpace(c.Freelancer.FirstName + " " + c.Freelancer.LastName)

	// The proposal row changes again if the contract is later cancelled, so the accept time is the
	// earlier of its last change and the moment the contract was created from it.
	accepted := c.CreatedAt
	if !proposal.UpdatedAt.IsZero() && proposal.UpdatedAt.Before(accepted) {
		accepted = proposal.UpdatedAt
	}

	ptr := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}

	steps := []TimelineStep{
		{Key: "job_offered", Label: "Job Offered", Done: true, At: ptr(job.CreatedAt), Note: "Posted by " + client},
		{Key: "proposal_received", Label: "Proposal Received", Done: true, At: ptr(proposal.CreatedAt),
			Note: fmt.Sprintf("%s bid £%.2f", freelancer, proposal.BidAmount)},
		{Key: "proposal_accepted", Label: "Proposal Accepted", Done: true, At: ptr(accepted), Note: client + " hired " + freelancer},
		{Key: "completed_by_client", Label: "Completed By Client", Done: c.ClientCompleted, At: c.ClientCompletedAt, Note: client},
		{Key: "completed_by_freelancer", Label: "Completed By Freelancer", Done: c.FreelancerCompleted, At: c.FreelancerCompletedAt, Note: freelancer},
		{Key: "job_completed", Label: "Job Completed", Done: c.CompletedAt != nil, At: c.CompletedAt, Note: "Both sides confirmed"},
	}

	var d models.Dispute
	if disputeID == "" || s.db.Preload("FiledBy").Preload("ResolvedBy").First(&d, "id = ?", disputeID).Error != nil {
		return steps, nil
	}
	filer := strings.TrimSpace(d.FiledBy.FirstName + " " + d.FiledBy.LastName)
	raised := d.CreatedAt
	steps = append(steps, TimelineStep{
		Key: "dispute_raised", Label: "Dispute Raised", Done: true, At: &raised,
		Note: fmt.Sprintf("%s (%s): %s", filer, d.FiledByRole, d.Reason),
	})

	outcome := TimelineStep{Key: "dispute_outcome", Label: "Dispute Resolved"}
	if d.Status == models.DisputeStatusResolved {
		outcome.Done, outcome.At = true, d.ResolvedAt
		outcome.Note = decisionText(d.PayoutAction, d.Outcome)
		if by := strings.TrimSpace(d.ResolvedBy.FirstName + " " + d.ResolvedBy.LastName); by != "" {
			outcome.Note += " Decided by " + by + "."
		}
	}
	return append(steps, outcome), nil
}
