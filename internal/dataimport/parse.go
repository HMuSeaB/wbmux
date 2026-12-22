package dataimport

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Table 是解析后的二维表格：Headers 是规范化后的列名，Rows 与 Headers 等长。
//
// 单元格类型：string、float64（xlsx 数字）、bool、nil（空）。CSV 一律为 string。
type Table struct {
	Headers []string
	Rows    [][]any
}

// ParseFile 按扩展名解析 .xlsx / .csv / .tsv。
func ParseFile(filePath, sheet string) (*Table, error) {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".xlsx":
		grid, err := readXLSX(filePath, sheet)
		if err != nil {
			return nil, err
		}
		return tableFromGrid(grid)
	case ".xls":
		return nil, fmt.Errorf("暂不支持旧版 .xls，请在 Excel 中另存为 .xlsx 或导出 CSV")
	case ".parquet":
		return nil, fmt.Errorf("暂不支持 Parquet，请先转为 .xlsx 或 CSV")
	case ".csv", ".tsv":
		return parseCSV(filePath, ext == ".tsv")
	default:
		return nil, fmt.Errorf("不支持的表格格式 %q（支持 .xlsx / .csv / .tsv）", ext)
	}
}

// tableFromGrid 把 xlsx 网格转成 Table：第一条非空行当表头，数据行对齐到表头列数。
func tableFromGrid(grid [][]any) (*Table, error) {
	headerRow := -1
	for i, row := range grid {
		for _, v := range row {
			if !isEmpty(v) {
				headerRow = i
				break
			}
		}
		if headerRow >= 0 {
			break
		}
	}
	if headerRow < 0 {
		return nil, fmt.Errorf("表格为空")
	}
	rawHeaders := grid[headerRow]
	// 表头自身末尾的空列已由 trimGrid 去掉；中间空列保留并命名为 column_N。
	headers := normalizeHeaders(rawHeaders)
	colCount := len(headers)

	rows := make([][]any, 0, len(grid)-headerRow-1)
	for r := headerRow + 1; r < len(grid); r++ {
		src := grid[r]
		// 超出表头范围且非空的单元格说明表格列比表头多（Schema 漂移），明确报错
		// 而不是静默截断丢数据。
		if len(src) > colCount {
			for c := colCount; c < len(src); c++ {
				if !isEmpty(src[c]) {
					return nil, fmt.Errorf("第 %d 行存在表头之外的列（第 %d 列有值），请检查表头是否缺列", r+1, c+1)
				}
			}
		}
		row := make([]any, colCount)
		allEmpty := true
		for c := 0; c < colCount && c < len(src); c++ {
			row[c] = normalizeCell(src[c])
			if !isEmpty(row[c]) {
				allEmpty = false
			}
		}
		if allEmpty {
			continue
		}
		rows = append(rows, row)
	}
	return &Table{Headers: headers, Rows: rows}, nil
}

// normalizeCell 把 xlsx 的数值/字符串做轻量整理：整数值的 float64 保持 float64
// （better-sqlite3 会按整数/浮点存储），空白字符串转 nil。
func normalizeCell(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return nil
		}
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return s
	}
	return v
}

// parseCSV 读取 CSV/TSV。第一条记录是表头，空行跳过。
func parseCSV(filePath string, tab bool) (*Table, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("打开表格失败: %w", err)
	}
	defer f.Close()

	r := csv.NewReader(f)
	if tab {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	first, err := r.Read()
	if err == io.EOF {
		return nil, fmt.Errorf("表格为空")
	}
	if err != nil {
		return nil, fmt.Errorf("读取 CSV 失败: %w", err)
	}
	// 去 UTF-8 BOM：Excel 导出的 CSV 常带。
	if len(first) > 0 {
		first[0] = strings.TrimPrefix(first[0], "\ufeff")
	}
	rawHeaders := make([]any, len(first))
	for i, s := range first {
		rawHeaders[i] = s
	}
	headers := normalizeHeaders(rawHeaders)
	colCount := len(headers)

	var rows [][]any
	line := 1
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		line++
		if err != nil {
			return nil, fmt.Errorf("读取 CSV 第 %d 行失败: %w", line, err)
		}
		if len(rec) > colCount {
			extra := false
			for c := colCount; c < len(rec); c++ {
				if strings.TrimSpace(rec[c]) != "" {
					extra = true
					break
				}
			}
			if extra {
				return nil, fmt.Errorf("第 %d 行有 %d 列，多于表头的 %d 列，请检查表头是否缺列", line, len(rec), colCount)
			}
		}
		row := make([]any, colCount)
		allEmpty := true
		for c := 0; c < colCount && c < len(rec); c++ {
			if rec[c] != "" {
				row[c] = rec[c]
				allEmpty = false
			}
		}
		if allEmpty {
			continue
		}
		rows = append(rows, row)
	}
	return &Table{Headers: headers, Rows: rows}, nil
}

// normalizeHeaders 把原始表头规范成安全、唯一、非保留的列名。
//
// 规则：
//   - 去首尾空白，控制字符换成空格；
//   - 空表头命名成 column_<序号>；
//   - 与内部保留列（_wbmux_ 前缀）冲突时加 src_ 前缀；
//   - 不区分大小写去重，重复的追加 _2、_3…
func normalizeHeaders(raw []any) []string {
	used := map[string]bool{}
	out := make([]string, len(raw))
	for i, v := range raw {
		name := headerText(v)
		if name == "" {
			name = "column_" + strconv.Itoa(i+1)
		}
		if strings.HasPrefix(strings.ToLower(name), "_wbmux_") {
			name = "src_" + name
		}
		cand := name
		for n := 2; used[strings.ToLower(cand)]; n++ {
			cand = name + "_" + strconv.Itoa(n)
		}
		used[strings.ToLower(cand)] = true
		out[i] = cand
	}
	return out
}

func headerText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return cleanHeader(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return cleanHeader(fmt.Sprint(x))
	}
}

func cleanHeader(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
