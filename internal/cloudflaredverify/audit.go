package cloudflaredverify

import ("fmt";"strings";"time")

// AuditLine: one keyword audit row per periodic caller run.
func AuditLine(ts time.Time, checks []Check, b Budget) string {
 r := Judge(checks, b)
 fields := []string{
  "ts=" + ts.UTC().Format(time.RFC3339), "cloudflaredverify.Judge",
  fmt.Sprintf("single_writer=%t", b.SingleWriter), "writer=" + b.WriterID,
  fmt.Sprintf("checks=%d", len(checks)), fmt.Sprintf("failures=%d", len(r.Failures)),
  "failure_list=" + strings.Join(r.Failures, ","),
 }
 if r.OK { fields = append(fields, "VERDICT=pass") } else { fields = append(fields, "VERDICT=fail") }
 return strings.Join(fields, " ")
}
