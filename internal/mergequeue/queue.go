// Package mergequeue implements FIFO combination-gate queue semantics:
// only the head entry may be verified and only the head holds the main
// write right (single writer); parked entries wait in the beta lot.
package mergequeue

type Entry struct {
	Branch  string
	HeadSHA string
	Parked  bool
}

type Result struct {
	Branch  string
	HeadSHA string
	Success bool
}

type Queue struct {
	entries []Entry
	done    []Result
}

func New() *Queue { return &Queue{} }

// headIndex is the single scan behind Head/CanWrite/Advance.
func (q *Queue) headIndex() int {
	for i, e := range q.entries {
		if !e.Parked {
			return i
		}
	}
	return -1
}

func (q *Queue) find(branch string) int {
	for i, e := range q.entries {
		if e.Branch == branch {
			return i
		}
	}
	return -1
}

// Enqueue appends branch at the tail; duplicate branch is rejected.
func (q *Queue) Enqueue(branch, headSHA string) bool {
	if q.find(branch) >= 0 {
		return false
	}
	q.entries = append(q.entries, Entry{Branch: branch, HeadSHA: headSHA})
	return true
}

// Head returns the first non-parked entry: the only verifiable one.
func (q *Queue) Head() (Entry, bool) {
	if i := q.headIndex(); i >= 0 {
		return q.entries[i], true
	}
	return Entry{}, false
}

// CanWrite reports the single-writer right: head only.
func (q *Queue) CanWrite(branch string) bool {
	h, ok := q.Head()
	return ok && h.Branch == branch
}

// Advance settles the head: success dequeues it, failure ejects it;
// either way the outcome is recorded and the next entry becomes head.
func (q *Queue) Advance(success bool) (Entry, bool) {
	i := q.headIndex()
	if i < 0 {
		return Entry{}, false
	}
	e := q.entries[i]
	q.entries = append(q.entries[:i], q.entries[i+1:]...)
	q.done = append(q.done, Result{Branch: e.Branch, HeadSHA: e.HeadSHA, Success: success})
	return e, true
}

// Park moves branch to the beta lot: it keeps its place but is skipped.
func (q *Queue) Park(branch string) bool { return q.setParked(branch, true) }

// Unpark returns branch from the beta lot to active queueing.
func (q *Queue) Unpark(branch string) bool { return q.setParked(branch, false) }

func (q *Queue) setParked(branch string, parked bool) bool {
	if i := q.find(branch); i >= 0 {
		q.entries[i].Parked = parked
		return true
	}
	return false
}

func (q *Queue) List() []Entry  { return append([]Entry(nil), q.entries...) }
func (q *Queue) Done() []Result { return append([]Result(nil), q.done...) }
