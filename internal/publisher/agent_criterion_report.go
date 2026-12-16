package publisher

import (
	"fmt"
	"strconv"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type agentCriterionCopy struct {
	title, boundary, criterion, result, passed, failed, missing, taskLink string
}

func agentCriterionReportCopy(language string) agentCriterionCopy {
	switch language {
	case "zh-CN":
		return agentCriterionCopy{"Agent 原始验收条件证据", "以下按冻结的原始顺序展示提交 %s 的独立验证器结果。缺少证据时请人工复核。这些结果不是代码平台 CI、人工验收或平台审批，合并仍由 GitHub/GitLab 规则决定。", "原始条件", "验证证据", "通过", "失败", "缺少证据，需人工复核", "在 Open Review 查看原始条件与详细证据"}
	case "ja":
		return agentCriterionCopy{"Agent の元の受け入れ基準の証拠", "以下はコミット %s の独立検証結果を元の基準の順に示しています。証拠がない項目は手動で確認してください。プラットフォームの CI、人による受け入れ、承認ではありません。マージの可否は GitHub/GitLab のルールに従います。", "元の基準", "検証結果", "合格", "不合格", "証拠なし、手動確認が必要", "Open Review で基準と証拠を開く"}
	case "es":
		return agentCriterionCopy{"Evidencia de los criterios originales del agente", "Estos resultados del verificador independiente corresponden al commit %s y siguen el orden de los criterios originales. La evidencia faltante requiere revisión manual. Esto no equivale a CI de la plataforma, aceptación humana ni aprobación. GitHub/GitLab decide si se puede fusionar según sus reglas.", "Criterio original", "Evidencia", "Superado", "Fallido", "Sin evidencia, requiere revisión manual", "Abrir los criterios y la evidencia en Open Review"}
	default:
		return agentCriterionCopy{"Agent original acceptance evidence", "These independent verifier results for commit %s follow the original frozen criterion order. Review missing evidence manually. This is not provider CI, human acceptance, or platform approval. GitHub/GitLab rules still decide merging.", "Original criterion", "Verifier evidence", "Passed", "Failed", "Missing evidence · review manually", "Open the original criteria and detailed evidence in Open Review"}
	}
}

func agentCriterionReviewComponents(job domain.ReviewJob, context ReviewContext, language string) []MarkdownComponent {
	summary := context.AgentCriterionReview
	if summary == nil || len(summary.Results) == 0 || !fullCommitSHA(job.HeadSHA) {
		return nil
	}
	copy := agentCriterionReportCopy(language)
	rows := make([][]string, 0, len(summary.Results))
	for i, result := range summary.Results {
		state := copy.missing
		switch result {
		case "passed":
			state = copy.passed
		case "failed":
			state = copy.failed
		}
		rows = append(rows, []string{strconv.Itoa(i + 1), state})
	}
	components := []MarkdownComponent{
		Heading{Level: 3, Text: copy.title},
		Paragraph{Text: fmt.Sprintf(copy.boundary, codeSpan(job.HeadSHA))},
		Table{Headers: []string{copy.criterion, copy.result}, Rows: rows},
	}
	if link := safeConsoleLink(context.ConsoleAgentWorkURL); link != "" && summary.TaskID != uuid.Nil {
		components = append(components, Paragraph{Text: fmt.Sprintf("[%s](%s?task=%s)", copy.taskLink, link, summary.TaskID)})
	}
	return components
}
