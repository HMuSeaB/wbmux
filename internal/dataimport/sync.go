package dataimport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// SyncResult 是一次同步的结果摘要。
type SyncResult struct {
	JobID          string        `json:"jobId"`
	Table          string        `json:"table"`
	DBPath         string        `json:"dbPath"`
	Source         string        `json:"source"`
	Sheet          string        `json:"sheet,omitempty"`
	Seen           int           `json:"seen"`
	Inserted       int           `json:"inserted"`
	Skipped        int           `json:"skipped"`
	Created        bool          `json:"created,omitempty"`
	AddedColumns   []string      `json:"addedColumns,omitempty"`
	MissingColumns []string      `json:"missingColumns,omitempty"`
	Note           string        `json:"note,omitempty"`
	Duration       time.Duration `json:"-"`
}

// SyncJob 执行一次"解析源表 → 增量去重 → 写入 SQLite"，并回写任务状态。
//
// 去重语义：每条源记录算一个稳定行键（默认整行内容；配置了 KeyColumns 时只取
// 这些列），作为 SQLite 表的主键 `_wbmux_row_key`，用 INSERT OR IGNORE 写入。
// 因此重复运行/重复行不会重复进库；只有出现新的行键才会新增行。
// SQLite 表结构变化：新增列自动 ALTER TABLE ADD COLUMN；消失的列保留旧列，
// 只在结果里如实报告。
func SyncJob(probe *variant.Probe, job Job) (SyncResult, error) {
	start := time.Now()
	res := SyncResult{JobID: job.ID, Table: job.Table, Source: job.Source, Sheet: job.Sheet}

	fail := func(err error) (SyncResult, error) {
		res.Duration = time.Since(start)
		recordRun(job.ID, func(j *Job) {
			now := time.Now()
			j.LastRunAt = &now
			j.LastStatus = "error"
			j.LastError = headText(err.Error(), 500)
		})
		return res, err
	}

	tbl, err := ParseFile(job.Source, job.Sheet)
	if err != nil {
		return fail(err)
	}

	keyCols := job.KeyColumns
	if len(keyCols) > 0 {
		keyCols, err = resolveKeyColumns(tbl.Headers, keyCols)
		if err != nil {
			return fail(err)
		}
	}

	keys, err := computeRowKeys(tbl, keyCols)
	if err != nil {
		return fail(err)
	}

	dbPath, err := ResolveDBPath(job)
	if err != nil {
		return fail(err)
	}
	res.DBPath = dbPath
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return fail(fmt.Errorf("创建数据库目录失败: %w", err))
	}
	config.GuardRealWrite(dbPath)

	rt, err := findSQLiteRuntime(probe)
	if err != nil {
		return fail(err)
	}

	out, err := runImport(rt, importSpec{
		DBPath:     dbPath,
		Table:      job.Table,
		Columns:    tbl.Headers,
		Rows:       tbl.Rows,
		Keys:       keys,
		Source:     job.Source,
		Sheet:      job.Sheet,
		KeyColumns: keyCols,
		Job:        importJob{ID: job.ID, Name: job.Name},
	})
	if err != nil {
		return fail(err)
	}

	res.Seen = out.Seen
	res.Inserted = out.Inserted
	res.Skipped = out.Skipped
	res.Created = out.Created
	res.AddedColumns = out.AddedColumns
	res.MissingColumns = out.MissingColumns
	res.Note = schemaNote(out.AddedColumns, out.MissingColumns)
	res.Duration = time.Since(start)

	recordRun(job.ID, func(j *Job) {
		now := time.Now()
		j.LastRunAt = &now
		j.LastStatus = "ok"
		j.LastError = ""
		j.LastSeen = out.Seen
		j.LastInserted = out.Inserted
		j.LastSkipped = out.Skipped
		j.LastSchemaNote = res.Note
	})
	return res, nil
}

// recordRun 把一次运行的结果写回任务配置；任务不在配置里（理论上不该发生）
// 时静默跳过，避免测试或临时调用被状态回写拖失败。
func recordRun(id string, fn func(*Job)) {
	if strings.TrimSpace(id) == "" {
		return
	}
	_, _ = UpdateJob(id, func(j *Job) error {
		fn(j)
		return nil
	})
}

func schemaNote(added, missing []string) string {
	var parts []string
	if len(added) > 0 {
		parts = append(parts, "新增列："+strings.Join(added, "、"))
	}
	if len(missing) > 0 {
		parts = append(parts, "本次未出现的旧列（保留原数据）："+strings.Join(missing, "、"))
	}
	return strings.Join(parts, "；")
}

// computeRowKeys 为每一行算稳定去重键（SHA-256 十六进制）。
//
// 默认用整行（列名+值），这样同一条数据无论出现在哪一行都得到同一个键；
// 配置了 keyCols 时只用这些列。列名参与哈希，避免"把两列对调后键没变"。
func computeRowKeys(tbl *Table, keyCols []string) ([]string, error) {
	idxs := make([]int, 0, len(tbl.Headers))
	if len(keyCols) > 0 {
		want := map[string]int{}
		for i, h := range tbl.Headers {
			want[h] = i
			want[strings.ToLower(h)] = i
		}
		for _, k := range keyCols {
			idx, ok := want[k]
			if !ok {
				idx, ok = want[strings.ToLower(k)]
			}
			if !ok {
				return nil, fmt.Errorf("主键列 %q 不在当前表头中", k)
			}
			idxs = append(idxs, idx)
		}
	} else {
		for i := range tbl.Headers {
			idxs = append(idxs, i)
		}
	}

	keys := make([]string, len(tbl.Rows))
	for r, row := range tbl.Rows {
		h := sha256.New()
		for _, c := range idxs {
			h.Write([]byte(tbl.Headers[c]))
			h.Write([]byte{0x1f})
			enc, err := canonicalCell(row[c])
			if err != nil {
				return nil, fmt.Errorf("第 %d 行第 %d 列无法序列化: %w", r+1, c+1, err)
			}
			h.Write(enc)
			h.Write([]byte{0x1e})
		}
		keys[r] = hex.EncodeToString(h.Sum(nil))
	}
	return keys, nil
}

// canonicalCell 把单元格值编码成带类型区分的稳定字节串：数字 1 与字符串 "1"
// 不是同一条数据，不能哈希到同一个键上。
func canonicalCell(v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return []byte("null"), nil
	case string:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		return append([]byte("s:"), b...), nil
	case bool:
		if x {
			return []byte("b:1"), nil
		}
		return []byte("b:0"), nil
	case float64:
		return []byte("n:" + strconv.FormatFloat(x, 'g', -1, 64)), nil
	case int:
		return []byte("n:" + strconv.Itoa(x)), nil
	case int64:
		return []byte("n:" + strconv.FormatInt(x, 10)), nil
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		return append([]byte("j:"), b...), nil
	}
}

// DueJobs 返回当前到点该同步的启用任务（手动任务 IntervalMinutes=0 不参与）。
func DueJobs(now time.Time) ([]Job, error) {
	st, err := LoadJobs()
	if err != nil {
		return nil, err
	}
	var due []Job
	for _, j := range st.Jobs {
		if !j.Enabled || j.IntervalMinutes <= 0 {
			continue
		}
		if j.LastRunAt == nil {
			due = append(due, j)
			continue
		}
		if now.Sub(*j.LastRunAt) >= time.Duration(j.IntervalMinutes)*time.Minute {
			due = append(due, j)
		}
	}
	return due, nil
}
