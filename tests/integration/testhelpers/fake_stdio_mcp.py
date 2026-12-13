#!/usr/bin/env python3
"""假 stdio MCP server（集成测试替身，仅协议边界 mock——规则 7 允许）。

实现 MCP stdio JSON-RPC 最小握手：initialize → notifications/initialized →
tools/list。探活（临时客户端 Connect）与 ResourceMgr 真连接均可通过。
"""
import json
import sys

TOOLS = {
    "tools": [
        {
            "name": "echo",
            "description": "Echo back the input text",
            "inputSchema": {
                "type": "object",
                "properties": {"text": {"type": "string"}},
            },
        }
    ]
}


def main() -> None:
    # 用 readline 迭代而非 `for line in sys.stdin`：后者在管道下有 read-ahead
    # 缓冲，客户端保持 stdin 打开时单行请求会滞留缓冲直至超时（探活 10s 红）。
    for line in iter(sys.stdin.readline, ""):
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError:
            continue
        method = req.get("method", "")
        req_id = req.get("id")
        if req_id is None:
            continue  # notification
        if method == "initialize":
            # 回显客户端请求的协议版本（客户端可能校验版本一致性）
            result = {
                "protocolVersion": (req.get("params") or {}).get(
                    "protocolVersion", "2025-03-26"
                ),
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "fake-echo-mcp", "version": "0.0.1"},
            }
        elif method == "tools/list":
            result = TOOLS
        elif method == "tools/call":
            result = {
                "content": [{"type": "text", "text": json.dumps(req.get("params", {}).get("arguments", {}))}]
            }
        else:
            result = {}
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": req_id, "result": result}) + "\n")
        sys.stdout.flush()


if __name__ == "__main__":
    main()
