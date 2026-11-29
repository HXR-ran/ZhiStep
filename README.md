# 知阶课堂 ZhiStep

面向课堂的分层诊断式教学系统：教师布置诊断题，学生作答后按“诊断 → 追问 → 复测”路径逐题巩固，教师端实时查看完成情况与教学报告。学生另有独立的 AI 自学空间。

## 功能

**教师端**
- 课堂管理：新建/编辑/删除课堂，分享课程码、链接与二维码
- 作业管理：按学科从已审核题库选题布置，支持查看题目、结束、重开、重命名、删除
- 学科题库：搜索、学科筛选、待审核筛选、批量审核、题目增删改、AI 批量出题
- 实时学情、错因诊断、分层练习、教学报告（CSV 导出）、学习档案
- 教学资料管理，课堂与资料关联
- Agent 工作台：接入 DeepSeek，生成教学建议、分析教学资料
- 数据与设置：JSON 备份导出/恢复、服务端保存检测

**学生端**
- 课程码 + 昵称加入，支持同名与恢复码续学
- 作业列表与逐题作答，答错进入追问、答对进入复测，完成后展示巩固反馈
- 课程/作业结束后只读，已提交记录保留

**自学空间**
- ISBN 扫码/手动查询书目（豆瓣优先，内置书目库兜底）
- 个人书架、服务端学习档案（恢复密钥跨设备同步）
- AI 生成学习路线与单元，单元打卡、AI 自测、向 AI 提问、B 站等资源推荐

## 技术栈

- 后端：Go（标准库 `net/http`），单文件内嵌页面与书目库
- 前端：原生 HTML/CSS/JavaScript，无框架、无构建步骤
- 数据：本地 JSON 文件持久化，带修订号乐观锁与滚动备份
- AI：DeepSeek API（可配置），本地模型可选

## 目录结构

```
main.go            服务入口、教师/学生 API、课堂与作业模型
self.go            自学空间 API、书目与 AI 调用
archive.go         自学档案服务端存储
vision.go          图片/视觉识别辅助
teacher.html       教师端单页
student.html       学生端单页
self.html          自学空间单页
isbn.js  qrcode.js 前端辅助脚本
catalog.json       内置书目库
seed.json          内置诊断题库
*_test.go          Go 单元测试
Start.cmd          Windows 启动脚本
```

## 运行

要求：Go 1.20+（开发构建）；运行可直接使用 `ZhiStep.exe`。

```bash
# 构建
go build -trimpath -ldflags="-s -w" -o ZhiStep.exe .

# 运行（默认监听 8000 端口）
./ZhiStep.exe
```

启动后终端会输出：
- 教师端地址（每次启动生成新的私有 key）
- 学生端地址与自学访问码

Windows 下双击 `Start.cmd` 即可。程序数据保存在软件所在目录，放在桌面、文档、D 盘等任意有写入权限的位置都可以直接运行。

## 数据与配置

| 文件 | 说明 |
|---|---|
| `classroom-data.json` | 课堂、学生、题库、资料主数据（运行时生成） |
| `classroom-data.json.rev` | 数据修订号 |
| `classroom-data.json.prev` | 每次保存前的滚动备份 |
| `ai-config.json` | AI 服务配置（含密钥，自行创建，不入库） |
| `study-archives/` | 学生自学档案（运行时生成） |

以上运行数据与密钥均不纳入版本控制。

## 测试

```bash
go test .
```

覆盖数据迁移与校验、空数据保护、学生答题状态机（诊断/追问/复测/完成）、作业与课程状态、自学档案并发修订等。

## 云端部署

仓库已包含 `Dockerfile` 与 `render.yaml`，可直接在 Render 创建免费 Web Service：

1. 用 GitHub 登录 [Render](https://dashboard.render.com)
2. New → Blueprint，选择本仓库
3. 按提示填写 `TEACHER_KEY`（教师端私钥），确认免费套餐并部署
4. 部署完成后访问 `https://<服务名>.onrender.com/teacher?key=<TEACHER_KEY>`

也可用任意支持 Docker 的平台：镜像监听 `PORT` 环境变量，数据文件位于容器内 `/app`，演示数据由 `deploy/demo-data.json` 提供。
