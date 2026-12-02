# 更强 AI 分支设计（feature/stronger-ai）

## 目标
1. 把决策质量从启发式规则升级到天凤高段位水平
2. 行为拟人化：近优随机 + 高斯延迟 + 偶发"思考很久"，降低机械感
   （注意：拟人化只能降低统计特征上的突兀度，不能消除封号风险——风险自担）

## 路线
| 阶段 | 内容 | 产出 |
|-----|------|-----|
| P1 已完成 | engine/ 适配层（DecisionEngine 接口 + GameView 快照 + 启发式包装） | 可插拔骨架 |
| P2 | akochan 子进程集成（局面序列化 + 协议 + 进程管理 + 超时回退） | akochan 决策 |
| P3 | 拟人随机采样（近优 softmax + ε-等价类）+ 延迟模型升级（按局面复杂度调整思考时长） | 行为分布接近人类 |
| P4（可选） | Mortal（深度 RL，需 ONNX 运行时与模型文件，体积大） | 顶强度 |

## 为什么选 akochan 打头阵
- 单 exe、无模型文件依赖（对比 Mortal 要 libtorch/onnxruntime + 数百 MB 模型）
- 机器人生态验证充分（akochan-toggle / amatsukaze 均以它为核心）
- 输出各候选评分 → 天然支持近优随机采样

## 接入点
auto_action.go 的 calcDiscardAction / calcMeldAction 在分支上改为调用
engine.Get().Decide(&GameView{...})，失败回退现有逻辑——主线行为不变。

## 风险与边界
- akochan 需要自行编译（MSVC/mingw 均可），产出 akochan.exe 约 1-2MB
- 每次决策一次 IPC，延迟 <100ms，不影响 5s 出牌窗口
- 拟人随机不能规避对局内容审查（如异常和牌率），只能让节奏/选择分布更自然
