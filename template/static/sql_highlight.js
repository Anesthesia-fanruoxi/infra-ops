// sql_highlight.js 极简 SQL 语法高亮（DDL / 慢日志里的语句共用）。
//
// 不引第三方库（项目无 npm，vendor 只带必需件），单遍正则分词 + 逐段转义后套 <span>。
// **先转义再拼接**：SQL 里出现 `<`、`&` 完全可能（字符串常量、注释），
// 直接 v-html 原始文本就是注入面。
//
// 只做词法着色，不解析语法：判错一个词的代价只是颜色不对，不影响可读性；
// 而做完整解析器在这个场景下收益为零。
(function () {
  function esc(s) {
    return String(s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
  }

  // 关键字：DDL 与常见 DML（慢日志里也会看到 SELECT/UPDATE）。
  // 注意分号不能省：`var KW = {}` 的下一行以 `(` 开头，ASI 会把它解析成 {}(...) 调用。
  var KW = {};
  ('CREATE ALTER DROP TRUNCATE RENAME TABLE INDEX KEY PRIMARY UNIQUE FOREIGN REFERENCES '
    + 'CONSTRAINT NOT NULL DEFAULT AUTO_INCREMENT COMMENT ENGINE CHARSET COLLATE CHARACTER SET '
    + 'IF EXISTS ADD MODIFY CHANGE COLUMN AFTER FIRST USING BTREE HASH ON DELETE UPDATE CASCADE '
    + 'RESTRICT NO ACTION ZEROFILL UNSIGNED SIGNED GENERATED ALWAYS AS STORED VIRTUAL '
    + 'PARTITION BY RANGE LIST VALUES LESS THAN VISIBLE INVISIBLE FULLTEXT SPATIAL WITH PARSER '
    + 'ROW_FORMAT STATS_PERSISTENT AUTO_INCREMENT OFFLINE ONLINE ALGORITHM LOCK NONE SHARED '
    + 'EXCLUSIVE INSTANT INPLACE COPY SELECT FROM WHERE INSERT INTO JOIN LEFT RIGHT INNER '
    + 'OUTER GROUP ORDER LIMIT OFFSET HAVING UNION ALL DISTINCT CASE WHEN THEN ELSE END AND OR '
    + 'IN IS LIKE BETWEEN ASC DESC EXPLAIN ANALYZE SHOW GRANT REVOKE USE REPLACE').split(' ')
    .forEach(function (w) { if (w) KW[w] = true })

  // 数据类型
  var TY = {};
  ('INT INTEGER TINYINT SMALLINT MEDIUMINT BIGINT DECIMAL NUMERIC FLOAT DOUBLE REAL BIT BOOL BOOLEAN '
    + 'CHAR VARCHAR BINARY VARBINARY TEXT TINYTEXT MEDIUMTEXT LONGTEXT BLOB TINYBLOB MEDIUMBLOB '
    + 'LONGBLOB DATE TIME DATETIME TIMESTAMP YEAR JSON ENUM GEOMETRY POINT LINESTRING POLYGON').split(' ')
    .forEach(function (w) { if (w) TY[w] = true })

  // 分组顺序即优先级：注释 → 字符串 → 反引号标识符 → 数字 → 单词 → 标点
  // 字符串只处理 '' 转义（MySQL 默认写法）；反斜杠转义在 DDL 里几乎不出现，不做
  var RE = /(--[^\n]*|\/\*[\s\S]*?\*\/)|('(?:''|[^'])*')|(`(?:``|[^`])*`)|\b(\d+(?:\.\d+)?)\b|([A-Za-z_][A-Za-z0-9_$]*)|([(),;=])/g

  window.highlightSQL = function (sql) {
    var s = sql == null ? '' : String(sql)
    if (!s) return ''
    var out = ''
    var last = 0
    var m
    RE.lastIndex = 0
    while ((m = RE.exec(s))) {
      if (m.index > last) out += esc(s.slice(last, m.index))
      if (m[1]) {
        out += '<span class="sql-c">' + esc(m[1]) + '</span>'
      } else if (m[2]) {
        out += '<span class="sql-s">' + esc(m[2]) + '</span>'
      } else if (m[3]) {
        out += '<span class="sql-i">' + esc(m[3]) + '</span>'
      } else if (m[4]) {
        out += '<span class="sql-n">' + esc(m[4]) + '</span>'
      } else if (m[5]) {
        var up = m[5].toUpperCase()
        if (KW[up]) out += '<span class="sql-k">' + esc(m[5]) + '</span>'
        else if (TY[up]) out += '<span class="sql-t">' + esc(m[5]) + '</span>'
        else out += esc(m[5])
      } else if (m[6]) {
        out += '<span class="sql-p">' + esc(m[6]) + '</span>'
      } else {
        out += esc(m[0])
      }
      last = m.index + m[0].length
    }
    if (last < s.length) out += esc(s.slice(last))
    return out
  }
})()
