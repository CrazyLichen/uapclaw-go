// webError.ts WS 错误形状（webClient.createWebError 产物；队列按 code 分类，
// 这里只声明最小结构避免 import 真实 client 引发循环依赖）
export interface WebErrorLike {
  message?: string;
  code?: string;
}
