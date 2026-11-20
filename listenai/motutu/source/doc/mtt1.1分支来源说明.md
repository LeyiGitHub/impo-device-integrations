# mtt1.1 分支来源说明

## 结论

`D:\work\mhzw\arcs-mini\smart-car` 当前所在分支是 `mtt1.1`。

该分支不是直接从 `master` 或 `dev-board` 切出的，而是**从 `feature/aliyun-lingxin-integration` 切出来的**。

更准确地说：

- `mtt1.1` 分支创建时，`HEAD` 正位于 `feature/aliyun-lingxin-integration`
- 随后从该 `HEAD` 创建并切换到了 `mtt1.1`
- 当前 `mtt1.1` 的上游跟踪分支是 `origin/mtt1.1`

## 证据

### 1. 当前分支与上游

执行结果可归纳为：

- 当前分支：`mtt1.1`
- 当前跟踪：`origin/mtt1.1`

对应命令：

```bash
git branch --show-current
git status --short --branch
git branch -vv
```

### 2. 分支创建记录

`git reflog` 显示：

```text
mtt1.1@{2026-09-04 09:59:11 +0800}: branch: Created from HEAD
HEAD@{2026-09-04 09:59:11 +0800}: checkout: moving from feature/aliyun-lingxin-integration to mtt1.1
```

这说明：

1. `mtt1.1` 是从当时的 `HEAD` 创建的
2. 当时的 `HEAD` 所在分支就是 `feature/aliyun-lingxin-integration`

对应命令：

```bash
git reflog show --date=iso mtt1.1
git reflog --date=iso --all
```

### 3. 提交点一致

查询时看到以下几个引用都指向同一个提交：

- `mtt1.1`
- `origin/mtt1.1`
- `feature/aliyun-lingxin-integration`
- `origin/feature/aliyun-lingxin-integration`

共同提交为：

```text
b544bd4a
```

这说明 `mtt1.1` 创建时，确实是从 `feature/aliyun-lingxin-integration` 当时所在提交点分出的。

对应命令：

```bash
git branch -vv
git log --graph --oneline --decorate --all --simplify-by-decoration -n 40
```

## 与其他分支的关系

按本次检查结果：

- `mtt1.1` 与 `feature/aliyun-lingxin-integration` 当前在同一提交点：`b544bd4a`
- `dev-board` 位于另一条线：`cffc36ab`
- `master` 的可见基线为：`1b6f449e`

所以当前最合理的关系描述是：

```text
master
  └─ feature/xiaoche
      └─ feature/motutu1.1
          └─ feature/aliyun-lingxin-integration
              └─ mtt1.1
```

注意：上图用于表达当前可见提交关系和分支演进方向，不代表每一步都是通过 `git branch` 直接创建，也可能包含历史 merge / push / 远端同步过程。

## 一句话结论

`smart-car` 仓库当前的 `mtt1.1` 分支，是**从 `feature/aliyun-lingxin-integration` 切出来的**，只是现在它自己跟踪的是 `origin/mtt1.1`。
