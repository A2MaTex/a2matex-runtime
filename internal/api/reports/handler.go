package reports

import (
	"context"
	"errors"
	"net/http"

	apiresponse "github.com/A2MaTex/a2matex-runtime/internal/api/response"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/gin-gonic/gin"
)

type Reader interface {
	Reports(context.Context, execution.ReportQuery) (execution.ReportPage, error)
}

type Handler struct{ reader Reader }

func NewHandler(reader Reader) *Handler { return &Handler{reader: reader} }

func (h *Handler) Development(ctx *gin.Context) { h.read(ctx, constants.ExecutionKindDevelopment) }
func (h *Handler) Product(ctx *gin.Context)     { h.read(ctx, constants.ExecutionKindProduct) }

func (h *Handler) read(ctx *gin.Context, kind string) {
	id := ctx.Param("runGroupId")
	query, ok := decodeRequest(id, ctx.Request)
	if !ok {
		fail(ctx, xerror.ErrExecutionInvalidInput)
		return
	}
	if h == nil || h.reader == nil {
		fail(ctx, xerror.ErrExecutionLifecycleInvalid)
		return
	}
	page, err := h.reader.Reports(ctx.Request.Context(), execution.ReportQuery{RunGroupID: id, Kind: kind, AfterOrdinal: query.AfterOrdinal, Limit: query.Limit})
	if err != nil {
		fail(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, PageResponse(page))
}

func fail(ctx *gin.Context, cause error) {
	status := http.StatusInternalServerError
	failure := apiresponse.Error{Code: constants.APIErrorCodeInternal, Message: constants.APIErrorMessageInternal}
	switch {
	case errors.Is(cause, xerror.ErrExecutionInvalidInput):
		status = http.StatusBadRequest
		failure.Code, failure.Message = constants.APIErrorCodeInvalidRequest, constants.APIErrorMessageInvalidRequest
	case errors.Is(cause, xerror.ErrExecutionNotFound):
		status = http.StatusNotFound
		failure.Code, failure.Message = constants.APIErrorCodeResourceNotFound, constants.APIErrorMessageResourceNotFound
	case errors.Is(cause, xerror.ErrExecutionPersistence), errors.Is(cause, xerror.ErrExecutionCommitUnknown), errors.Is(cause, xerror.ErrRecoveryIntegrity):
		failure.Code, failure.Message = constants.PersistenceFailed, constants.APIErrorMessageReportReadFailed
	}
	apiresponse.AbortWithCause(ctx, status, failure, xerror.WithOperation("read_execution_reports", cause))
}
