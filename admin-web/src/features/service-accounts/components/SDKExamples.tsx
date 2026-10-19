import { useTranslation } from "react-i18next";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";

const EXAMPLES = {
  typescript: `import { createClient } from "@opengent/sdk";

const client = createClient({
  baseUrl: process.env.OPENGENT_BASE_URL,
  apiKey: process.env.OPENGENT_API_KEY,
  tenant: process.env.OPENGENT_TENANT,
});
const projects = await client.projects.list();
console.log(projects.items);`,
  python: `import json
import os
from urllib.request import Request, urlopen

request = Request(
    os.environ["OPENGENT_BASE_URL"].rstrip("/") + "/api/v1/projects",
    headers={
        "Authorization": "Bearer " + os.environ["OPENGENT_API_KEY"],
        "X-OpenGent-Tenant": os.environ["OPENGENT_TENANT"],
    },
)
with urlopen(request, timeout=30) as response:
    print(json.load(response)["items"])`,
  go: `package main

import (
    "context"
    "fmt"

    opengent "github.com/opengent7/opengent/sdk/go"
    "github.com/opengent7/opengent/sdk/go/gen"
)

func main() {
    // Reads OPENGENT_BASE_URL, OPENGENT_API_KEY and OPENGENT_TENANT
    client, err := opengent.New(opengent.Options{})
    if err != nil { panic(err) }
    projects, err := client.Projects.List(context.Background(), &gen.ListProjectsParams{})
    if err != nil { panic(err) }
    fmt.Println(projects.Items)
}`,
};

export function SDKExamples() {
  const { t } = useTranslation("serviceAccounts");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("examples.title")}</CardTitle>
        <CardDescription>{t("examples.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <Tabs defaultValue="typescript">
          <TabsList>
            {(Object.keys(EXAMPLES) as (keyof typeof EXAMPLES)[]).map((language) => (
              <TabsTrigger key={language} value={language}>
                {t(`examples.${language}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          {(Object.entries(EXAMPLES) as [keyof typeof EXAMPLES, string][]).map(
            ([language, code]) => (
              <TabsContent key={language} value={language} className="pt-4">
                <pre className="overflow-x-auto rounded-lg border bg-muted p-4 text-xs">
                  <code>{code}</code>
                </pre>
              </TabsContent>
            ),
          )}
        </Tabs>
      </CardContent>
    </Card>
  );
}
