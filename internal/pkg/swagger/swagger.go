// Package swagger menyajikan Swagger UI dan spesifikasi OpenAPI hasil generate Swaggo.
package swagger

import (
	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// SpecPath adalah lokasi spesifikasi JSON.
const SpecPath = "/swagger/doc.json"

// Register memasang Swagger UI di /swagger/index.html.
func Register(r gin.IRoutes) {
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
}
