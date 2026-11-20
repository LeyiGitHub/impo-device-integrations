import { createApp } from "vue";
import { Button, ConfigProvider, Drawer, Slider, Tabs, Tag } from "@arco-design/web-vue";
import "@arco-design/web-vue/es/button/style/css.js";
import "@arco-design/web-vue/es/config-provider/style/css.js";
import "@arco-design/web-vue/es/drawer/style/css.js";
import "@arco-design/web-vue/es/message/style/css.js";
import "@arco-design/web-vue/es/slider/style/css.js";
import "@arco-design/web-vue/es/tabs/style/css.js";
import "@arco-design/web-vue/es/tag/style/css.js";

import App from "./App.vue";
import "./styles.css";

const app = createApp(App);
[Button, ConfigProvider, Drawer, Slider, Tabs, Tag].forEach((component) => app.use(component));
app.mount("#app");
