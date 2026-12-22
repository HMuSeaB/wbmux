// Package dataimport 把 Excel / CSV 表格增量导入 SQLite，供 BI 看板直接读取。
//
// 设计目标与文章里的链路一致：数据源（Excel/CSV）→ 定时增量去重 → SQLite
// 单文件 → 任意 BI（Metabase / Superset）直接读库。全程本地、确定性逻辑，
// 不调用任何大模型，也就不消耗积分。
//
// 零第三方依赖：xlsx 与 csv 用标准库解析；写 SQLite 复用客户端自带的
// Electron（ELECTRON_RUN_AS_NODE）和 better-sqlite3，与 internal/migrate
// 同一思路。
package dataimport

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// readXLSX 读取 xlsx 的第一个（或指定名字的）工作表，返回矩形网格。
//
// 第一行不一定是表头：调用方负责取第一行非空行作表头。这里只负责把单元格
// 类型（共享字符串/内联字符串/数字/布尔/日期）还原成 Go 值：string、float64、
// bool 或 nil（空单元格）。
func readXLSX(filePath, sheetName string) ([][]any, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, fmt.Errorf("打开 xlsx 失败: %w", err)
	}
	defer zr.Close()

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[strings.ToLower(f.Name)] = f
	}

	shared, err := readSharedStrings(files)
	if err != nil {
		return nil, err
	}
	dateStyles, date1904, err := readStylesAndDateMode(files)
	if err != nil {
		return nil, err
	}
	target, err := findSheetTarget(files, sheetName)
	if err != nil {
		return nil, err
	}
	f, ok := files[strings.ToLower(target)]
	if !ok {
		return nil, fmt.Errorf("xlsx 中找不到工作表文件 %s", target)
	}
	grid, err := readSheetXML(f, shared, dateStyles, date1904)
	if err != nil {
		return nil, err
	}
	return trimGrid(grid), nil
}

// trimGrid 去掉尾部全空的行与列，并补齐成矩形。
func trimGrid(grid [][]any) [][]any {
	maxCol := 0
	for _, row := range grid {
		for i := len(row) - 1; i >= 0; i-- {
			if !isEmpty(row[i]) {
				if i+1 > maxCol {
					maxCol = i + 1
				}
				break
			}
		}
	}
	lastRow := -1
	for r, row := range grid {
		for i := 0; i < len(row) && i < maxCol; i++ {
			if !isEmpty(row[i]) {
				lastRow = r
				break
			}
		}
	}
	if lastRow < 0 || maxCol == 0 {
		return nil
	}
	out := make([][]any, lastRow+1)
	for r := 0; r <= lastRow; r++ {
		row := make([]any, maxCol)
		for c := 0; c < maxCol && c < len(grid[r]); c++ {
			row[c] = grid[r][c]
		}
		out[r] = row
	}
	return out
}

func isEmpty(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok {
		return s == ""
	}
	return false
}

func readZipFile(files map[string]*zip.File, name string) ([]byte, error) {
	f, ok := files[strings.ToLower(name)]
	if !ok {
		return nil, fmt.Errorf("xlsx 缺少 %s", name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", name, err)
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// readSharedStrings 读取 xl/sharedStrings.xml。富文本会拆成多个 <r><t>，
// 需要拼接；注音 <rPh> 里的 <t> 不是正文，跳过。
func readSharedStrings(files map[string]*zip.File) ([]string, error) {
	raw, err := readZipFile(files, "xl/sharedStrings.xml")
	if err != nil {
		// 没有共享字符串表是合法的（全是内联字符串/数字）。
		if strings.Contains(err.Error(), "缺少") {
			return nil, nil
		}
		return nil, err
	}
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	var out []string
	inSI, inRPh, inT := 0, 0, 0
	var sb strings.Builder
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 sharedStrings 失败: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI++
				sb.Reset()
			case "rPh":
				if inSI > 0 {
					inRPh++
				}
			case "t":
				if inSI > 0 && inRPh == 0 {
					inT++
				}
			}
		case xml.CharData:
			if inT > 0 {
				sb.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				if inT > 0 {
					inT--
				}
			case "rPh":
				if inRPh > 0 {
					inRPh--
				}
			case "si":
				if inSI > 0 {
					inSI--
					if inSI == 0 {
						out = append(out, sb.String())
					}
				}
			}
		}
	}
	return out, nil
}

// readStylesAndDateMode 解析单元格样式（判断日期列）与 1904 日期系统开关。
func readStylesAndDateMode(files map[string]*zip.File) (map[int]bool, bool, error) {
	date1904 := false
	if raw, err := readZipFile(files, "xl/workbook.xml"); err == nil {
		dec := xml.NewDecoder(strings.NewReader(string(raw)))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "workbookPr" {
				for _, a := range se.Attr {
					if a.Name.Local == "date1904" {
						v := strings.ToLower(strings.TrimSpace(a.Value))
						date1904 = v == "1" || v == "true"
					}
				}
				break
			}
		}
	}

	out := map[int]bool{}
	raw, err := readZipFile(files, "xl/styles.xml")
	if err != nil {
		return out, date1904, nil // 没有样式表：全部按非日期处理
	}
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	customDate := map[int]bool{}
	// xf 可能在 numFmt 之前/之后出现；先收集 numFmt，再按文档顺序收集 cellXfs 时
	// 大概率已经拿到；为稳妥把 xf 的 numFmtId 先存下来，最后统一判定。
	var xfFmtIDs []int
	inNumFmts, inCellXfs := 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, date1904, fmt.Errorf("解析 styles.xml 失败: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmts":
				inNumFmts++
			case "numFmt":
				if inNumFmts > 0 {
					id, code := -1, ""
					for _, a := range t.Attr {
						switch a.Name.Local {
						case "numFmtId":
							id, _ = strconv.Atoi(a.Value)
						case "formatCode":
							code = a.Value
						}
					}
					if id >= 0 {
						customDate[id] = looksLikeDateFormat(code)
					}
				}
			case "cellXfs":
				inCellXfs++
			case "xf":
				if inCellXfs > 0 {
					id := 0
					for _, a := range t.Attr {
						if a.Name.Local == "numFmtId" {
							id, _ = strconv.Atoi(a.Value)
						}
					}
					xfFmtIDs = append(xfFmtIDs, id)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "numFmts":
				if inNumFmts > 0 {
					inNumFmts--
				}
			case "cellXfs":
				if inCellXfs > 0 {
					inCellXfs--
				}
			}
		}
	}
	for idx, id := range xfFmtIDs {
		if builtinDateFmt(id) || customDate[id] {
			out[idx] = true
		}
	}
	return out, date1904, nil
}

func builtinDateFmt(id int) bool {
	switch {
	case id >= 14 && id <= 22:
		return true
	case id >= 27 && id <= 36:
		return true
	case id >= 45 && id <= 47:
		return true
	case id >= 50 && id <= 58:
		return true
	}
	return false
}

// looksLikeDateFormat 去掉引号文本、转义字符与方括号条件后，看是否含日期时间占位符。
func looksLikeDateFormat(code string) bool {
	var b strings.Builder
	inQuote, inBracket := false, false
	escaped := false
	for _, r := range code {
		if escaped {
			escaped = false
			continue
		}
		switch {
		case r == '\\':
			escaped = true
		case r == '"':
			inQuote = !inQuote
		case r == '[' && !inQuote:
			inBracket = true
		case r == ']' && !inQuote:
			inBracket = false
		case inQuote || inBracket:
			// 跳过
		default:
			if r < 128 {
				b.WriteRune(r)
			}
		}
	}
	s := strings.ToLower(b.String())
	if strings.ContainsAny(s, "ydhs") {
		return true
	}
	return strings.Contains(s, "m") && (strings.Contains(s, "0") || strings.Contains(s, "/"))
}

type sheetRef struct {
	name string
	rid  string
}

func readSheets(files map[string]*zip.File) ([]sheetRef, error) {
	raw, err := readZipFile(files, "xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	var sheets []sheetRef
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 workbook.xml 失败: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		var ref sheetRef
		for _, a := range se.Attr {
			switch {
			case a.Name.Local == "name":
				ref.name = a.Value
			case a.Name.Local == "id" && a.Name.Space != "":
				ref.rid = a.Value
			}
		}
		sheets = append(sheets, ref)
	}
	return sheets, nil
}

func findSheetTarget(files map[string]*zip.File, want string) (string, error) {
	sheets, err := readSheets(files)
	if err != nil {
		return "", err
	}
	if len(sheets) == 0 {
		return "", fmt.Errorf("xlsx 中没有工作表")
	}
	idx := 0
	if want = strings.TrimSpace(want); want != "" {
		found := -1
		for i, s := range sheets {
			if s.name == want {
				found = i
				break
			}
		}
		if found < 0 {
			names := make([]string, 0, len(sheets))
			for _, s := range sheets {
				names = append(names, s.name)
			}
			return "", fmt.Errorf("工作表 %q 不存在，可选：%s", want, strings.Join(names, "、"))
		}
		idx = found
	}
	ref := sheets[idx]

	if raw, err := readZipFile(files, "xl/_rels/workbook.xml.rels"); err == nil {
		dec := xml.NewDecoder(strings.NewReader(string(raw)))
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", fmt.Errorf("解析 workbook.xml.rels 失败: %w", err)
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "Relationship" {
				continue
			}
			var id, target string
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "Id":
					id = a.Value
				case "Target":
					target = a.Value
				}
			}
			if id != "" && id == ref.rid && target != "" {
				if strings.HasPrefix(target, "/") {
					return strings.TrimPrefix(path.Clean(target), "/"), nil
				}
				return path.Clean(path.Join("xl", target)), nil
			}
		}
	}
	// 关系表缺失时按位置兜底。
	return fmt.Sprintf("xl/worksheets/sheet%d.xml", idx+1), nil
}

// readSheetXML 解析工作表，返回按行列索引的网格（稀疏单元格会补齐）。
func readSheetXML(f *zip.File, shared []string, dateStyles map[int]bool, date1904 bool) ([][]any, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("打开工作表失败: %w", err)
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)

	var grid [][]any
	rowIdx := -1
	colIdx := -1
	inCell := false
	curType := ""
	curStyle := -1
	curVal := strings.Builder{}
	inV, inIS, inT, inRPh := 0, 0, 0, 0
	curInline := strings.Builder{}
	flush := func() {
		if !inCell || rowIdx < 0 {
			return
		}
		for len(grid) <= rowIdx {
			grid = append(grid, nil)
		}
		for len(grid[rowIdx]) <= colIdx {
			grid[rowIdx] = append(grid[rowIdx], nil)
		}
		var v any
		raw := curVal.String()
		switch curType {
		case "s":
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 0 && n < len(shared) {
				v = shared[n]
			}
		case "inlineStr":
			v = curInline.String()
		case "str":
			v = raw
		case "b":
			v = raw == "1" || strings.EqualFold(raw, "true")
		case "e":
			v = raw
		case "d":
			v = raw
		default:
			if strings.TrimSpace(raw) != "" {
				if num, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
					if curStyle >= 0 && dateStyles[curStyle] {
						v = excelSerialToTime(num, date1904)
					} else {
						v = num
					}
				} else {
					v = raw
				}
			}
		}
		grid[rowIdx][colIdx] = v
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析工作表 XML 失败: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				r := len(grid)
				for _, a := range t.Attr {
					if a.Name.Local == "r" {
						if n, err := strconv.Atoi(a.Value); err == nil && n > 0 {
							r = n - 1
						}
					}
				}
				rowIdx = r
				colIdx = -1
			case "c":
				inCell = true
				curType = ""
				curStyle = -1
				curVal.Reset()
				curInline.Reset()
				newCol := colIdx + 1
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "r":
						if c, ok := colFromRef(a.Value); ok {
							newCol = c
						}
					case "t":
						curType = a.Value
					case "s":
						if n, err := strconv.Atoi(a.Value); err == nil {
							curStyle = n
						}
					}
				}
				colIdx = newCol
			case "v":
				if inCell {
					inV++
				}
			case "is":
				if inCell {
					inIS++
				}
			case "rPh":
				if inIS > 0 {
					inRPh++
				}
			case "t":
				if inCell && inIS > 0 && inRPh == 0 {
					inT++
				}
			}
		case xml.CharData:
			if inV > 0 {
				curVal.Write(t)
			}
			if inT > 0 {
				curInline.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				if inV > 0 {
					inV--
				}
			case "t":
				if inT > 0 {
					inT--
				}
			case "rPh":
				if inRPh > 0 {
					inRPh--
				}
			case "is":
				if inIS > 0 {
					inIS--
				}
			case "c":
				if inCell {
					flush()
				}
				inCell = false
			case "row":
				inCell = false
				colIdx = -1
			}
		}
	}
	return grid, nil
}

// colFromRef 把 "BC12" 这类引用里的列字母转成 0 起始列号。
func colFromRef(ref string) (int, bool) {
	n := 0
	seen := false
	for _, r := range ref {
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		if r < 'A' || r > 'Z' {
			break
		}
		seen = true
		n = n*26 + int(r-'A'+1)
	}
	if !seen {
		return 0, false
	}
	return n - 1, true
}

// excelSerialToTime 把 Excel 日期序列号转成可读文本。
//
// 1900 系统按 Excel 的闰年 bug 用 1899-12-30 作基准；1904 系统用 1904-01-01。
// 纯日期用 YYYY-MM-DD，带时间用 YYYY-MM-DD HH:MM:SS（本地挂钟时间，不加时区）。
func excelSerialToTime(serial float64, date1904 bool) string {
	if serial <= 0 {
		return ""
	}
	base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	if date1904 {
		base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	days := int(serial)
	frac := serial - float64(days)
	secs := int(frac*86400 + 0.5)
	t := base.AddDate(0, 0, days).Add(time.Duration(secs) * time.Second)
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04:05")
}
