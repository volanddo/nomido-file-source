package indexer

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	storageProvider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

// SpaceIndexer re-indexes one space.
type SpaceIndexer interface {
	IndexSpace(spaceID *storageProvider.StorageSpaceId, forceRescan bool) error
}

// SpaceLister lists all storage spaces. It must use the service-account
// context: the backfill never acts for a user.
type SpaceLister func(ctx context.Context) ([]*storageProvider.StorageSpace, error)

// KnownIDs reports which of the given resource ids still have a document in
// the search index (trashed documents included).
type KnownIDs func(ids []string) (map[string]bool, error)

const (
	stateBackfill     = "nomidocloud.backfill"
	stateBackfillDone = "nomidocloud.backfill.done"
	stateTextModel    = "nomidocloud.text_model"

	backfillQueueLimit = 64
	backfillPollEvery  = 5 * time.Second
	sweepBatchSize     = 200

	checkModelEvery = 10 * time.Minute
	sweepEvery      = 6 * time.Hour
	tickEvery       = time.Minute
)

// Maintenance runs the background backfill of existing files, the re-embedding
// on AI text-model changes and the orphan sweep of the text/vector cache.
type Maintenance struct {
	store  *nomidostore.Store
	vec    *vecindex.Index
	ai     *aiclient.Client
	idx    SpaceIndexer
	list   SpaceLister
	known  KnownIDs
	schema int
	logger log.Logger
}

// NewMaintenance creates the maintenance runner. schema is the current
// search.SchemaVersion; when the stored state differs, every space is
// re-indexed once.
func NewMaintenance(store *nomidostore.Store, vec *vecindex.Index, ai *aiclient.Client, idx SpaceIndexer, list SpaceLister, known KnownIDs, schema int, logger log.Logger) *Maintenance {
	return &Maintenance{
		store:  store,
		vec:    vec,
		ai:     ai,
		idx:    idx,
		list:   list,
		known:  known,
		schema: schema,
		logger: logger,
	}
}

// Run backfills once, then checks the AI model every 10 minutes and sweeps
// orphaned cache entries every 6 hours until ctx is done. An unfinished backfill
// is retried on every tick, so a restart resumes from the first space not yet
// recorded in nomidocloud.backfill.done.
func (m *Maintenance) Run(ctx context.Context) error {
	m.atStart(ctx)
	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()
	var sinceModel, sinceSweep time.Duration
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sinceModel += tickEvery
			sinceSweep += tickEvery
			if sinceModel >= checkModelEvery {
				sinceModel = 0
				if err := m.CheckModel(ctx); err != nil {
					m.logger.Warn().Err(err).Msg("nomido maintenance: model check failed")
				}
			}
			if sinceSweep >= sweepEvery {
				sinceSweep = 0
				if err := m.Sweep(ctx); err != nil {
					m.logger.Warn().Err(err).Msg("nomido maintenance: sweep failed")
				}
			}
			if err := m.Backfill(ctx); err != nil {
				m.logger.Warn().Err(err).Msg("nomido maintenance: backfill failed, will retry")
			}
		}
	}
}

func (m *Maintenance) atStart(ctx context.Context) {
	if err := m.Backfill(ctx); err != nil {
		m.logger.Warn().Err(err).Msg("nomido maintenance: initial backfill failed, will retry")
	}
	if err := m.CheckModel(ctx); err != nil {
		m.logger.Warn().Err(err).Msg("nomido maintenance: initial model check failed")
	}
	if err := m.Sweep(ctx); err != nil {
		m.logger.Warn().Err(err).Msg("nomido maintenance: initial sweep failed")
	}
}

// Backfill re-indexes every space once when the stored schema version differs
// from the current one. Spaces run sequentially, mountpoints are skipped, and
// before each space the runner waits while the AI queue holds 64 jobs or more.
func (m *Maintenance) Backfill(ctx context.Context) error {
	current, _, err := m.store.GetState(stateBackfill)
	if err != nil {
		return err
	}
	if current == strconv.Itoa(m.schema) {
		return nil
	}
	done := map[string]bool{}
	if raw, ok, err := m.store.GetState(stateBackfillDone); err != nil {
		return err
	} else if ok {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			return err
		}
		for _, id := range list {
			done[id] = true
		}
	}
	spaces, err := m.list(ctx)
	if err != nil {
		return err
	}
	for _, space := range spaces {
		if err := ctx.Err(); err != nil {
			return err
		}
		if space.GetSpaceType() == "mountpoint" {
			continue
		}
		id := space.GetId().GetOpaqueId()
		if done[id] {
			continue
		}
		for {
			n, err := m.store.Queue().Len()
			if err != nil {
				return err
			}
			if n < backfillQueueLimit {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backfillPollEvery):
			}
		}
		if err := m.idx.IndexSpace(space.GetId(), true); err != nil {
			return err
		}
		done[id] = true
		list := make([]string, 0, len(done))
		for k := range done {
			list = append(list, k)
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		if err := m.store.PutState(stateBackfillDone, string(raw)); err != nil {
			return err
		}
	}
	return m.store.PutState(stateBackfill, strconv.Itoa(m.schema))
}

// CheckModel compares GET /health with the stored text model. On a change it
// queues an embed job for every cached text and drops the vectors of every
// model that is no longer in use. A health error is a no-op.
func (m *Maintenance) CheckModel(ctx context.Context) error {
	h, err := m.ai.Health(ctx)
	if err != nil {
		return nil
	}
	previous, _, err := m.store.GetState(stateTextModel)
	if err != nil {
		return err
	}
	if previous == h.TextModel {
		return nil
	}
	// collect first: Enqueue opens a write transaction and must not run
	// inside the ForEach read transaction (bbolt would deadlock)
	var jobs []nomidostore.Job
	err = m.store.Texts().ForEach(func(resourceID string, e nomidostore.TextEntry) error {
		jobs = append(jobs, nomidostore.Job{
			ResourceID:  resourceID,
			SpaceRootID: e.SpaceRootID,
			Version:     e.Version,
			Kind:        nomidostore.JobEmbed,
		})
		return nil
	})
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err := m.store.Queue().Enqueue(j); err != nil {
			return err
		}
	}
	models, err := m.vec.Models()
	if err != nil {
		return err
	}
	for _, model := range models {
		if model == h.TextModel || model == h.ClipModel {
			continue
		}
		if err := m.vec.DropModel(model); err != nil {
			return err
		}
	}
	return m.store.PutState(stateTextModel, h.TextModel)
}

// Sweep deletes the cached text, the vectors and the queued jobs of every
// resource that no longer has a document in the search index at all (trashed
// documents still count as known).
func (m *Maintenance) Sweep(ctx context.Context) error {
	ids := map[string]bool{}
	if err := m.store.Texts().ForEach(func(resourceID string, _ nomidostore.TextEntry) error {
		ids[resourceID] = true
		return nil
	}); err != nil {
		return err
	}
	models, err := m.vec.Models()
	if err != nil {
		return err
	}
	for _, model := range models {
		resIDs, err := m.vec.ResourceIDs(model)
		if err != nil {
			return err
		}
		for _, id := range resIDs {
			ids[id] = true
		}
	}
	batch := make([]string, 0, sweepBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		known, err := m.known(batch)
		if err != nil {
			return err
		}
		for _, id := range batch {
			if known[id] {
				continue
			}
			if err := m.store.Texts().Delete(id); err != nil {
				return err
			}
			if err := m.vec.Delete(id); err != nil {
				return err
			}
			if err := m.store.Queue().DropResource(id); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}
	for id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch = append(batch, id)
		if len(batch) >= sweepBatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
