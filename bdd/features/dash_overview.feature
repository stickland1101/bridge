# BDD 外环首个场景 (2027-01-01 用户令派发落地路3)
# S6 behavior: Then 写截图可指认物; S8 presentation: 预期无数据禁 Error/No Data 残留
Feature: dash 概览呈现
  作为 fleet 运营者
  打开 dash 概览时应看到真实状态
  而不是 Error / No Data 残留字样

  Scenario: dash 概览无 Error 与 No Data 残留
    Given dash 概览页可达
    When Playwright 打开 dash 概览并截图
    Then 渲染文本不含 "Error" 残留
    And 渲染文本不含 "No Data" 残留
    And 截图 artifact 已保存

  Scenario Outline: dash 概览残留词参数化
    Given dash 概览页可达
    When Playwright 打开 dash 概览并截图
    Then 渲染文本不含 "<word>" 残留

    Examples:
      | word    |
      | Error   |
      | No Data |
