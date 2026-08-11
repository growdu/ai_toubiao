package workers

// Task type constants for Asynq queues.
const (
	// TaskOutlineGenerate enqueues outline generation.
	TaskOutlineGenerate = "workflow:outline_generate"
	// TaskChapterGenerate enqueues chapter content generation.
	TaskChapterGenerate = "workflow:chapter_generate"
	// TaskAudit enqueues compliance audit.
	TaskAudit = "workflow:audit"
	// TaskExport enqueues document export.
	TaskExport = "workflow:export"
	// TaskFactFill enqueues the fact-filling step that sits between
	// outline approval and chapter generation. See fact_filling.go.
	TaskFactFill = "workflow:fact_fill"
)

// Queue names for Asynq.
const (
	QueuePlanner  = "planner"
	QueueChapter  = "chapter"
	QueueAuditor  = "auditor"
	QueueExporter = "exporter"
	// QueueFacts is the dedicated queue for fact-filling so it can be
	// rate-limited independently from the (much heavier) chapter queue.
	QueueFacts = "facts"
)
