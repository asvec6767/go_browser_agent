package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/playwright-community/playwright-go"
	openai "github.com/sashabaranov/go-openai"
)

type BrowserAgent struct {
	openaiClient *openai.Client
	pw           *playwright.Playwright
	browser      playwright.Browser
	page         playwright.Page
	context      context.Context
}

type PageState struct {
	URL      string    `json:"url"`
	Title    string    `json:"title"`
	Elements []Element `json:"elements"`
}

type Element struct {
	TagName  string   `json:"tag_name"`
	Text     string   `json:"text"`
	Type     string   `json:"type,omitempty"`
	ID       string   `json:"id,omitempty"`
	Classes  []string `json:"classes,omitempty"`
	Selector string   `json:"selector"`
}

type Action struct {
	Type      string `json:"type"` // click, type, navigate, wait, finish
	Selector  string `json:"selector,omitempty"`
	Text      string `json:"text,omitempty"`
	URL       string `json:"url,omitempty"`
	Reasoning string `json:"reasoning"`
}

func NewBrowserAgent(apiKey string) (*BrowserAgent, error) {
	err := playwright.Install(&playwright.RunOptions{DriverDirectory: ".driver", Browsers: []string{"chromium"}, Verbose: false})
	if err != nil {
		return nil, fmt.Errorf("could not install playwright: %v", err)
	}

	pw, err := playwright.Run(&playwright.RunOptions{DriverDirectory: ".driver", Browsers: []string{"chromium"}, Verbose: false})
	if err != nil {
		return nil, fmt.Errorf("could not start playwright: %v", err)
	}

	browser, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(false),
	})
	if err != nil {
		return nil, fmt.Errorf("could not launch browser: %v", err)
	}

	page, err := browser.NewPage()
	if err != nil {
		return nil, fmt.Errorf("could not create page: %v", err)
	}

	config := openai.DefaultConfig(apiKey)
	config.BaseURL = os.Getenv("BASE_URL")

	client := openai.NewClientWithConfig(config)
	// client := openai.NewClient(apiKey)

	return &BrowserAgent{
		openaiClient: client,
		pw:           pw,
		browser:      browser,
		page:         page,
		context:      context.Background(),
	}, nil
}

func (ba *BrowserAgent) GetPageState() (*PageState, error) {
	url := ba.page.URL()
	title, err := ba.page.Title()
	if err != nil {
		return nil, err
	}

	// Получаем интерактивные элементы
	elements, err := ba.page.QuerySelectorAll("button, input, textarea, a, span, [role='button'], [onclick]")
	if err != nil {
		return nil, err
	}
	// fmt.Println("все элементы страницы ", elements)

	var pageElements []Element
	for _, element := range elements {
		if len(pageElements) >= 200 {
			break
		}

		tagName, _ := element.GetAttribute("tagName")
		elementType, _ := element.GetAttribute("type")
		id, _ := element.GetAttribute("id")
		// classAttr, _ := element.GetAttribute("class")

		textContent, err := element.TextContent()
		if err != nil {
			continue
		}

		// Получаем селектор (упрощенно)
		selector := ba.getElementSelector(element)

		pageElements = append(pageElements, Element{
			TagName: strings.ToLower(tagName),
			Text:    strings.TrimSpace(textContent),
			Type:    elementType,
			ID:      id,
			// Classes:  strings.Split(classAttr, " "),
			Selector: selector,
		})
	}

	// fmt.Println("длина1массива", len(pageElements))

	return &PageState{
		URL:      url,
		Title:    title,
		Elements: pageElements,
	}, nil
}

func (ba *BrowserAgent) getElementSelector(element playwright.ElementHandle) string {
	// Упрощенная логика для получения селектора
	id, _ := element.GetAttribute("id")
	if id != "" {
		return "#" + id
	}

	text, _ := element.TextContent()
	if text != "" {
		return fmt.Sprintf("button:has-text('%s')", strings.TrimSpace(text))
	}

	return "button" // fallback
}

func (ba *BrowserAgent) DecideNextAction(task string, state *PageState) (*Action, error) {
	systemPrompt := `Ты AI агент, который управляет браузером. Тебе нужно анализировать текущее состояние страницы и решать, какое действие выполнить next.

Доступные действия:
- click: Кликнуть на элемент (указать селектор)
- type: Ввести текст в поле (указать селектор и текст)
- navigate: Перейти по URL (указать URL)
- wait: Подождать (2 секунды)
- finish: Задача завершена (Заданное действие уже выполнено)

Формат ответа JSON:
{
	"type": "click|type|navigate|wait|finish",
	"selector": "селектор элемента",
	"text": "текст для ввода",
	"url": "URL для перехода",
	"reasoning": "объяснение выбора действия"
}`

	stateJSON, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return nil, err
	}

	userPrompt := fmt.Sprintf(`Текущая задача: %s

Текущее состояние страницы:
URL: %s
Заголовок: %s
Доступные элементы:
%s

Какое следующее действие выполнить?`, task, state.URL, state.Title, strings.Trim(string(stateJSON), " "))

	resp, err := ba.openaiClient.CreateChatCompletion(
		ba.context,
		openai.ChatCompletionRequest{
			Model: os.Getenv("GPT_MODEL"),
			Messages: []openai.ChatCompletionMessage{
				{
					Role:    openai.ChatMessageRoleSystem,
					Content: systemPrompt,
				},
				{
					Role:    openai.ChatMessageRoleUser,
					Content: userPrompt,
				},
			},
			MaxTokens:   1000,
			Temperature: 0.7,
			// ResponseFormat: &openai.ChatCompletionResponseFormat{
			// 	Type: openai.ChatCompletionResponseFormatTypeJSONObject,
			// },
		},
	)

	if err != nil {
		return nil, err
	}

	var action Action
	err = json.Unmarshal([]byte(resp.Choices[0].Message.Content), &action)
	if err != nil {
		return nil, err
	}

	return &action, nil
}

func (ba *BrowserAgent) ExecuteAction(action *Action) error {
	fmt.Printf("Выполняю действие: %s\n", action.Type)
	fmt.Printf("Обоснование: %s\n", action.Reasoning)

	switch action.Type {
	case "click":
		if action.Selector == "" {
			return fmt.Errorf("selector required for click action")
		}
		return ba.page.Click(action.Selector)
	case "type":
		if action.Selector == "" || action.Text == "" {
			return fmt.Errorf("selector and text required for type action")
		}
		err := ba.page.Click(action.Selector)
		if err != nil {
			return err
		}
		// Очищаем поле перед вводом
		ba.page.Press(action.Selector, "Control+A")
		return ba.page.Fill(action.Selector, action.Text)
	case "navigate":
		if action.URL == "" {
			return fmt.Errorf("URL required for navigate action")
		}
		_, err := ba.page.Goto(action.URL)
		return err
	case "wait":
		time.Sleep(2 * time.Second)
		return nil
	case "finish":
		fmt.Println("Задача завершена!")
		return nil
	default:
		return fmt.Errorf("unknown action type: %s", action.Type)
	}
}

func (ba *BrowserAgent) RunTask(task string) error {
	fmt.Printf("Начинаем выполнение задачи: %s\n", task)

	maxSteps := 5
	for step := range maxSteps {
		fmt.Printf("\n--- Шаг %d ---\n", step+1)

		// 1. Получаем текущее состояние
		state, err := ba.GetPageState()
		// fmt.Println("текущее состояние", state)
		if err != nil {
			return err
		}

		// 2. Принимаем решение о следующем действии
		action, err := ba.DecideNextAction(task, state)
		fmt.Println("решение о следующем действии", action)
		if err != nil {
			return err
		}

		// 3. Выполняем действие
		if action.Type == "finish" {
			fmt.Println("✅ Задача успешно завершена!")
			return nil
		}

		err = ba.ExecuteAction(action)
		if err != nil {
			fmt.Printf("❌ Ошибка выполнения действия: %v\n", err)
			// Продолжаем несмотря на ошибки
		}

		// 4. Ждем обновления страницы
		time.Sleep(2 * time.Second)
	}

	return fmt.Errorf("достигнут лимит шагов (%d)", maxSteps)
}

func (ba *BrowserAgent) Close() {
	ba.browser.Close()
	ba.pw.Stop()
}

func main() {
	err := godotenv.Load()
	if err != nil {
		log.Fatal("Error loading .env file")
	}

	apiKey := os.Getenv("OPENAI_PROXY_API_KEY")
	if apiKey == "" {
		log.Fatal("OPENAI_PROXY_API_KEY environment variable is required")
	}

	agent, err := NewBrowserAgent(apiKey)
	if err != nil {
		log.Fatalf("Failed to create browser agent: %v", err)
	}
	defer agent.Close()

	reader := bufio.NewReader(os.Stdin)
	fmt.Print("Введите задачу для AI агента: ")
	task, _ := reader.ReadString('\n')
	task = strings.TrimSpace(task)

	if task == "" {
		task = "Открой Google, найди информацию про Golang и открой первую ссылку"
	}

	err = agent.RunTask(task)
	if err != nil {
		log.Printf("Task failed: %v", err)
	}

	fmt.Println("Нажмите Enter для выхода...")
	reader.ReadString('\n')
}
