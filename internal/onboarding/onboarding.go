// Package onboarding содержит сценарий интерактивного обучающего тура по порталу.
package onboarding

// Step — шаг тура: подсвечивает элемент на странице и даёт «потыкать».
type Step struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Text   string `json:"text"`
	Target string `json:"target,omitempty"` // CSS-селектор подсвечиваемого элемента
	Route  string `json:"route,omitempty"`  // на какой странице происходит шаг
	Action string `json:"action,omitempty"` // подсказка действия: click | edit | send
}

// Steps возвращает шаги демо-тура (от каталога до ИИ-помощника).
func Steps() []Step {
	return []Step{
		{
			ID:     "welcome",
			Title:  "Добро пожаловать в Gamma-IaaS demo",
			Text:   "Это демо-портал внутренней платформы инфраструктуры: каталог сервисов, ресурсы, etcd и ИИ-помощник. Пройдёмся по шагам — каждый шаг можно сразу потыкать.",
			Target: ".hero",
			Route:  "/",
		},
		{
			ID:     "own-foreign",
			Title:  "Свои и чужие сервисы",
			Text:   "Свои сервисы (ваша группа) — с кнопками управления. Чужие — только просмотр основной карточки: без etcd, ресурсов и логов.",
			Target: ".group-block",
			Route:  "/",
		},
		{
			ID:     "open-service",
			Title:  "Откройте карточку сервиса",
			Text:   "Нажмите на карточку своего сервиса, чтобы перейти в неё. Или нажмите «Далее» — тур перейдёт сам.",
			Target: `a.card-title[href="/services/s-billing-api"]`,
			Route:  "/",
			Action: "click",
		},
		{
			ID:     "etcd",
			Title:  "etcd: типизированные настройки",
			Text:   "Настройки сервиса хранятся в etcd и имеют типы: string, int, float, bool, json, duration, size. Измените значение в любом поле и нажмите «Сохранить» — ключ уйдёт в etcd, watch пришлёт событие. Невалидное значение будет отклонено правилом.",
			Target: "#etcd-root",
			Route:  "/services/s-billing-api",
			Action: "edit",
		},
		{
			ID:     "logs",
			Title:  "Логи подов",
			Text:   "Нажмите «Логи» у любого пода — посмотрим вывод из «кубера». Чужие сервисы логи не показывают.",
			Target: "#logs",
			Route:  "/services/s-billing-api",
			Action: "click",
		},
		{
			ID:     "resources",
			Title:  "Ресурсы и квоты",
			Text:   "Здесь ресурсы сервиса: PostgreSQL, Redis, Kafka-топики, memcached. Кнопка «+ Заказать ресурс» создаёт операцию в рамках квоты группы.",
			Target: "#resources",
			Route:  "/services/s-billing-api",
		},
		{
			ID:     "ai",
			Title:  "ИИ-помощник",
			Text:   "Спросите: «нужен новый сервис с постгресом». Агент выделит IP в NetBox, поднимет ВМ, задеплоит из GitLab и подготовит ресурсы — и вернёт отчёт с адресом и ручками.",
			Target: "#ai",
			Route:  "/services/s-billing-api",
			Action: "send",
		},
	}
}
