# 模組文件

每個模組一份文件，格式相同。實作或修改某個模組前先讀它的文件；改了模組的行為或介面，在同一個 commit 更新文件與相關契約。

模組地圖與匯入層次見 [ARCHITECTURE.md §4](../ARCHITECTURE.md#4-模組地圖)。

文件中的介面是**建議的形狀**，用來說明模組提供什麼能力。實作時可以依實際需要調整命名與參數，調整後同步更新本目錄與 [contracts/](../contracts/)。

## 範本

```markdown
# <模組名>

> 層：L? ｜ 層次：? ｜ 套件：`server/internal/<layer>/<name>`
> 匯入：… ｜ 被誰使用：…

## 職責
這個模組負責的事，一到三句。

## 擁有的資料
資料表或檔案，以及主要欄位。

## 提供的操作
建議的介面形狀，附一句說明。

## 事件
發出哪些、訂閱哪些，訂閱的後面用括號寫聽到後做什麼。清單必須和 contracts/events.md 相同，CI 的 archcheck 會比對；沒有任何事件的模組可以省略本節。

## 需要注入的介面
模組自己宣告、由組裝層注入的介面。

## 運作方式
關鍵行為、狀態機、演算法。

## 擴充點
之後要加東西時，從哪裡加。

## 驗收重點
測試要涵蓋的行為與量化指標。
```

## 清單

| 層 | 模組 |
|---|---|
| L1 基礎層 | [foundation.md](./foundation.md)（store、bus、audit、vault、host） |
| L2 領域層 | [identity](./identity.md)、[bots](./bots.md)、[messaging](./messaging.md)、[orchestrator](./orchestrator.md)、[engine](./engine.md)、[contextpack](./contextpack.md)、[policy](./policy.md)、[sharing](./sharing.md)、[files](./files.md)、[credentials](./credentials.md)、[governance](./governance.md)、[connectors](./connectors.md)、[sandbox](./sandbox.md)、[browser](./browser.md)、[scheduler](./scheduler.md)、[notify](./notify.md) |
| L3 邊界層 | [gateway](./gateway.md)、[mcp](./mcp.md)、[llmproxy](./llmproxy.md)、[control](./control.md) |
