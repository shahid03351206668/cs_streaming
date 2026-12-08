// disputetest checks dispute evidence comments and the dispute data returned by
// /api/contracts/list, against a local server and its local DB:
//
//	go run ./cmd/disputetest -db "$DB_URI"
//
// It creates users, a job, proposals, contracts and disputes. Uploading to S3
// needs AWS credentials, which a local server usually lacks; for that case the
// tool checks the upload fails cleanly and leaves nothing behind, and says so.
package main

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"tasksy/models"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type user struct{ name, email, id, token string }

type suite struct {
	api *API
	r   *Runner
	g   *gorm.DB
	run int64
	u   map[string]*user
	cat string
}

func main() {
	base := flag.String("base-url", "http://localhost:8080", "API base URL")
	dsn := flag.String("db", os.Getenv("DISPUTETEST_DB"), "the server's local Postgres DSN")
	flag.Parse()
	if strings.Contains(*base, "tasksy.co.uk") {
		fmt.Println("refusing to run against production")
		os.Exit(2)
	}
	if !strings.Contains(*dsn, "127.0.0.1") && !strings.Contains(*dsn, "localhost") {
		fmt.Println("-db must be a local database")
		os.Exit(2)
	}
	g, err := gorm.Open(postgres.Open(*dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fmt.Println("cannot open -db:", err)
		os.Exit(2)
	}
	s := &suite{api: newAPI(*base), r: &Runner{}, g: g, run: time.Now().Unix(), u: map[string]*user{}}
	fmt.Printf("%sDispute evidence test%s base=%s run=%d\n", colorBold, colorReset, *base, s.run)
	s.scenarios()
	s.hardDelete()
	s.r.Summary()
	os.Exit(s.r.ExitCode())
}

func (s *suite) register(name string) error {
	u := &user{name: name, email: fmt.Sprintf("disputetest-%d-%s@example.com", s.run, name)}
	st, resp, err := s.api.Form("/api/auth/register", "", url.Values{
		"first_name": {strings.Title(name)}, "last_name": {"Tester"}, "email": {u.email}, "password": {"Password123"},
		"phone_number": {fmt.Sprintf("+4479%08d", (s.run*7+int64(len(s.u)))%100000000)},
	})
	if err != nil {
		return err
	}
	if st != 200 && st != 201 {
		return fmt.Errorf("status %d: %s", st, errMsg(resp))
	}
	u.token, u.id = str(resp, "tokens", "access_token"), str(resp, "user", "id")
	s.u[name] = u
	return nil
}

// contract inserts a job, an accepted proposal and a contract directly: the
// payment flow that normally makes them is not what is being tested.
func (s *suite) contract(label, status string) (contractID, proposalID string, err error) {
	job := models.JobPost{CreatedByID: s.u["client"].id, CategoryID: s.cat, Title: "Disputetest " + label, Description: "x", Budget: 50, Status: models.JobStatusInProgress}
	if err = s.g.Create(&job).Error; err != nil {
		return
	}
	prop := models.Proposal{JobPostID: job.ID, FreelancerID: s.u["freelancer"].id, CoverLetter: "x", BidAmount: 50, Duration: 3, Status: "accepted"}
	if err = s.g.Create(&prop).Error; err != nil {
		return
	}
	c := models.Contract{
		JobPostID: job.ID, ProposalID: prop.ID, ClientID: s.u["client"].id, FreelancerID: s.u["freelancer"].id,
		Title: "Disputetest " + label, TotalAmount: 50, StartDate: time.Now(), EndDate: time.Now().Add(72 * time.Hour), Status: status,
	}
	if err = s.g.Create(&c).Error; err != nil {
		return
	}
	return c.ID, prop.ID, nil
}
