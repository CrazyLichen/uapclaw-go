// Package parser 提供文档解析抽象与具体解析器基座：把外部文档源
// （文件路径/URL）解析为统一 reranker.Document，供 Chunker 分块。
// 知识检索入库管线：本包解析 → chunker 分块 → ComputeChunkEmbeddings
// 嵌入 → VectorStore 入库。Parser 是管线第一站，与 Chunker 层
// （13.5-13.9）呈前后手关系——Parser 产 Document，Chunker 吃 Document。
// 图片文件经 ImageParser 解析：归档到 images/ 目录并经 ImageCaptioner
// 生成 caption，产出 metadata["image_path"] 供 13.4 多模态嵌入消费。
// PDF 文档经 PDFParser 双通道解析：ledongthuc 逐页文本 + pdfcpu 抽取嵌入
// 图片（落盘 images/）经 ImageCaptioner 生成 caption，文本与 caption 按页
// 拼接为单一 Document 文本。
// HTML/网页经三层链解析（13.14）：TxtMdParser ← HTMLFileParser（本地 .html
// 文件，主内容选择器定位+文本净化）← WebPageParser（URL 抓取下载，verify
// 密封 sum type 四变体配置 TLS）← WeChatArticleParser（微信公众号文章，
// div#js_content 正文抽取）。Python classmethod 覆写语义经非导出
// htmlParseDispatcher 接口注入实现（构造时指向最终实例）。
// 组合路由三件套（13.11）收口 Parser 层：AutoFileParser（扩展名 registry
// 路由 + metadata 四键增强）+ AutoLinkParser（docMatcher 双形态 URL 路由，
// 微信/网页先匹配先赢）+ AutoParser（顶层 URL/文件二选一，单入口
// parse(path_or_url)）。llm_client 经 AutoLinkParser 转发时字面剔除
// （对齐 Python 关键字调用天然不含）。
// 使用方式（对齐 Python Parser 继承体系）：
//   - 具体解析器：嵌入 BaseParser 并覆写 ParseContent（对齐 Python 仅覆写 _parse），
//     构造时 NewBaseParser(self) 注入自身
//   - 组合路由解析器（13.11 三件套）：嵌入 BaseParser 并覆写 Parse/Supports 整体路由
//   - 文件解析器注册：具体解析器文件 init() 调 RegisterParser 按扩展名注册工厂
//     （对齐 Python @register_parser 装饰器 import 时执行；重复扩展名 first-wins 跳过）；
//     运行时动态注册走 RegisterNewParser（last-wins 无条件覆盖）
//
// 文件目录：
//
//	parser/
//	├── doc.go                   # 包文档
//	├── base.go                  # Parser 接口 + ParseOptions + BaseParser 模板适配器（13.10）
//	├── registry.go              # parserRegistry + RegisterParser 注册骨架（13.16 带出自 auto_file_parser.py）
//	├── json_parser.go           # JSONParser：JSON 格式化解析（13.16）
//	├── txt_md_parser.go         # TxtMdParser：文本/Markdown 编码统计检测解析（13.16）
//	├── captioner.go             # ImageCaptioner 图片描述生成 + CpImage 归档（13.15）
//	├── image_parser.go          # ImageParser 图片解析（image_path 元数据产出）（13.15）
//	├── pdf_parser.go            # PDFParser：PDF gomupdf 统一链（词 bbox+图片 placement+caption，30.3）
//	├── pdfcoord.go              # gomupdf 提取门面：词框/图片字节/placement 单点收敛（30.3）
//	├── gen_pdf_fixture_test.go  # pdf fixture 生成器（-tags gen 显式触发，30.3）
//	├── docx_model.go            # docx stdlib 自研解析层：zip/rels/styles/块遍历/合并单元格/图片链（13.13）
//	├── word_parser.go           # WordParser：DOCX markdown 转换（13.13）+ 段落映射 sidecar（30.3）
//	├── excel_value.go           # cellValue 密封 sum type + cellStr/utils.PyFloatStr + excelize adapter（openpyxl 类型语义还原）（13.13）
//	├── excel_parser.go          # ExcelParser：行/列 Document 产出 + CSV/TSV（13.13）
//	├── docling_parser.go        # LegacyParser：.doc/.xls 老格式纯 Go 解析桥（docling 库，单体约束）
//	├── html_file_parser.go      # HTMLFileParser：本地 HTML 主内容/标题/文本净化共享工具链（13.14）
//	├── web_page_parser.go       # WebPageParser：网页 URL 下载解析 + verify 密封 sum type + URL 正则（13.14）
//	├── wechat_article_parser.go # WeChatArticleParser：微信公众号 js_content 正文抽取（13.14）
//	├── auto_file_parser.go      # AutoFileParser：扩展名路由 + metadata 四键增强 + RegisterNewParser last-wins（13.11）
//	├── auto_link_parser.go      # AutoLinkParser：docMatcher 双形态 URL 路由，微信/网页先匹配先赢（13.11）
//	├── auto_parser.go           # AutoParser：顶层路由 URL/文件二选一（13.11）
//	├── csv_markdown_parser.go   # CSV → Markdown 表格 parser（31.5m 批 1：WeKnora
//	├── image_docs.go            # 图片衍生文档统一构造（31.5l：caption/OCR 脱离原文流——
//	├── pdf_quality.go           # PDF 文本质量管线（31.5m 批 3：WeKnora docreader/parser/
//	├── pdf_quality_util.go      # 质量管线小助手（31.5m 批 3）：图片目录/写文件/JPEG 编码
//	└── ppt_parser.go            # PPTX 解析器（31.5d：WeKnora docparser/anydoc_pptx 能力对齐——
//
// 对应 Python 代码：openjiuwen/core/retrieval/indexing/processor/parser/
package parser
