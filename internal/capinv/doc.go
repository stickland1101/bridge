// Package capinv is the single source of truth for finite capacity caps.
//
// The bridge default is 0 = unlimited. A positive cap is only allowed when it
// is registered here with an explicit source: an external provider/deployment
// contract, a runtime-measured limit, or an operator-set hard limit. Watermarks
// and setpoints are not caps and must never truncate an effective target.
package capinv
